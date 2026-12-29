package sesion_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/AI27-Tech/pf-pkg-platform-go/outbox"

	"github.com/AI27-Tech/pf-svc-identidad/internal/sesion"
)

// TestEmisionGuardaSesionIDEnElIdP verifica DEC-188 #1 contra Postgres: tras
// registrar la fila de `sesion` (DEC-085, paso 3), el login le pasa al IdP el
// `sesion_id` de AI27 junto con el idp_session_id de esa misma fila.
func TestEmisionGuardaSesionIDEnElIdP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	pool, cerrar, ejecutar := prepararEsquema(t, ctx)
	defer cerrar()

	tenantID := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	sujetoID := "11111111-1111-1111-1111-111111111111"
	ejecutar(fmt.Sprintf(`INSERT INTO identidad.tenant (id, nombre, tipo) VALUES ('%s','AI27','interno')`, tenantID))
	ejecutar(fmt.Sprintf(`INSERT INTO identidad.sujeto (id, idp_subject, tenant_id) VALUES ('%s','idp-sub-1','%s')`, sujetoID, tenantID))

	var filaAlLinkear string
	prov := &linkerQueLeeFila{idpEmisor: idpEmisor{expira: time.Now().Add(time.Hour).UTC()}}
	prov.alLinkear = func(sesionID string) {
		_ = pool.QueryRow(ctx, `SELECT idp_session_id FROM identidad.sesion WHERE sesion_id = $1`, sesionID).Scan(&filaAlLinkear)
	}
	svc := sesion.NewServicio(prov, pool, outbox.NewPublisher(), nil,
		sesion.WithSujetoResolver(sujetoResolverFijo{ref: sesion.SujetoRef{SujetoID: sujetoID, TenantID: tenantID}}),
		sesion.WithExpiryPolicy(sesion.NewExpiryAtRefresh()),
		sesion.WithEmissionFlow(sesion.NewCompensatingEmissionFlow()),
	)

	em, err := svc.EmitirSesion(ctx, sesion.Credentials{Usuario: "u", Contrasena: "p", SegundoFactor: "123456"})
	if err != nil {
		t.Fatalf("EmitirSesion: %v", err)
	}

	want := [2]string{"idp-" + em.SesionID, em.SesionID}
	if len(prov.links) != 1 || prov.links[0] != want {
		t.Fatalf("LinkSesion = %v, se esperaba una llamada con %v", prov.links, want)
	}
	if filaAlLinkear != "idp-"+em.SesionID {
		t.Errorf("al llamar a LinkSesion la fila debía estar comprometida con su idp_session_id; se leyó %q", filaAlLinkear)
	}
}

// linkerQueLeeFila graba las llamadas a LinkSesion y, en cada una, lee la fila
// de `sesion` para comprobar que el registro ya se comprometió.
type linkerQueLeeFila struct {
	idpEmisor
	links     [][2]string
	alLinkear func(sesionID string)
}

func (p *linkerQueLeeFila) LinkSesion(_ context.Context, idpSessionID, sesionID string) error {
	p.links = append(p.links, [2]string{idpSessionID, sesionID})
	p.alLinkear(sesionID)
	return nil
}
