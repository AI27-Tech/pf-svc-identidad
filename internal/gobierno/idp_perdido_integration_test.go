package gobierno_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AI27-Tech/pf-pkg-platform-go/auth"
	"github.com/AI27-Tech/pf-pkg-platform-go/outbox"

	"github.com/AI27-Tech/pf-svc-identidad/internal/autorizacion"
	autzpg "github.com/AI27-Tech/pf-svc-identidad/internal/autorizacion/postgres"
	"github.com/AI27-Tech/pf-svc-identidad/internal/gobierno"
	gobpg "github.com/AI27-Tech/pf-svc-identidad/internal/gobierno/postgres"
	idhttp "github.com/AI27-Tech/pf-svc-identidad/internal/http"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp/memory"
)

// TestSubPerdidoEnElIdpPg fija, por HTTP y contra Postgres, qué responde cada
// operación cuando el IdP no encuentra al usuario (enmienda de DEC-192 #1):
// si el cambio ya se guardó en la base, 409 `idp_sync_pending` con el cambio
// local intacto; si todavía no se guardó nada (reactivar llama al IdP antes de
// escribir), 404 sin cambio local. En los dos casos hay UN solo intento: el
// IdP no va a encontrar al usuario en el segundo.
func TestSubPerdidoEnElIdpPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)

	prov := memory.New()
	idpMal := &idpPerdido{Provider: prov, llamadas: map[string]int{}}
	svc := gobierno.NewServicio(pool, outbox.NewPublisher(), idpMal,
		autzpg.NewSujetoRepo(pool), autzpg.NewAsignacionRolRepo(pool), gobpg.NewTrazaRepo(pool), revocadorGob(pool, prov), gobpg.NewAlcanceRepo(pool))
	h := idhttp.NewGobiernoHandlers(svc, svc, nil, actorFijo(admin1))
	pedir := func(id, cuerpo string, llama http.HandlerFunc) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/x", strings.NewReader(cuerpo))
		req.SetPathValue("id", id)
		req = req.WithContext(auth.ContextWithClaims(req.Context(), &auth.Claims{Subject: "sub-admin", Rol: "administrador"}))
		rec := httptest.NewRecorder()
		llama(rec, req)
		return rec
	}

	type conteoSQL struct {
		sql string
		n   int
	}
	casos := []struct {
		nombre   string
		preparar func(t *testing.T, id string) // antes de que el IdP pierda al usuario
		llamar   func(id string) *httptest.ResponseRecorder
		op       string // operación del IdP que se intenta una vez
		status   int
		codigo   string
		local    []conteoSQL // estado local esperado después de la respuesta
	}{
		{
			nombre: "editarSujeto",
			llamar: func(id string) *httptest.ResponseRecorder {
				return pedir(id, `{"nombre":"Nombre nuevo"}`, h.EditarSujeto)
			},
			op: "ActualizarNombre", status: http.StatusConflict, codigo: "idp_sync_pending",
			local: []conteoSQL{{`SELECT count(*) FROM identidad.sujeto WHERE id=$1 AND nombre='Nombre nuevo'`, 1}},
		},
		{
			nombre: "desactivarSujeto",
			llamar: func(id string) *httptest.ResponseRecorder { return pedir(id, "", h.DesactivarSujeto) },
			op:     "DeshabilitarUsuario", status: http.StatusConflict, codigo: "idp_sync_pending",
			local: []conteoSQL{
				{`SELECT count(*) FROM identidad.sujeto WHERE id=$1 AND NOT activo`, 1},
				{`SELECT count(*) FROM identidad.cambio_identidad WHERE sujeto_id=$1 AND tipo='sujeto.desactivado'`, 1},
			},
		},
		{
			nombre: "fijarRolSujeto con otro rol",
			llamar: func(id string) *httptest.ResponseRecorder { return pedir(id, `{"rol":"supervisor"}`, h.FijarRolSujeto) },
			op:     "MoverDeGrupo", status: http.StatusConflict, codigo: "idp_sync_pending",
			local: []conteoSQL{{`SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id=$1 AND rol_codigo='supervisor' AND revocado_en IS NULL`, 1}},
		},
		{
			// La resincronización no cambia nada local; lo que se comprueba es
			// que la asignación sigue igual y no se escribió traza.
			nombre: "fijarRolSujeto con el mismo rol (resincronización)",
			llamar: func(id string) *httptest.ResponseRecorder {
				return pedir(id, `{"rol":"monitorista"}`, h.FijarRolSujeto)
			},
			op: "MoverDeGrupo", status: http.StatusConflict, codigo: "idp_sync_pending",
			local: []conteoSQL{
				{`SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id=$1 AND rol_codigo='monitorista' AND revocado_en IS NULL`, 1},
				{`SELECT count(*) FROM identidad.cambio_identidad WHERE sujeto_id=$1`, 2}, // las dos del alta
			},
		},
		{
			// Reactivar habilita en el IdP ANTES de escribir: no hay nada
			// guardado que avisar, así que sigue siendo 404.
			nombre: "reactivarSujeto (antes de guardar)",
			preparar: func(t *testing.T, id string) {
				if rec := pedir(id, "", h.DesactivarSujeto); rec.Code != http.StatusNoContent {
					t.Fatalf("preparar: desactivar = %d %s", rec.Code, rec.Body)
				}
			},
			llamar: func(id string) *httptest.ResponseRecorder { return pedir(id, "", h.ReactivarSujeto) },
			op:     "HabilitarUsuario", status: http.StatusNotFound, codigo: "no_encontrado",
			local: []conteoSQL{
				{`SELECT count(*) FROM identidad.sujeto WHERE id=$1 AND NOT activo`, 1},
				{`SELECT count(*) FROM identidad.cambio_identidad WHERE sujeto_id=$1 AND tipo='sujeto.reactivado'`, 0},
			},
		},
	}
	for i, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			suj, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
				Nombre: "Moni", IdentificadorUsuario: fmt.Sprintf("moni.perdido%d@ai27.mx", i),
				Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
				ActorID: admin1, ActorEsAdmin: true,
			})
			if err != nil {
				t.Fatalf("alta previa: %v", err)
			}
			if c.preparar != nil {
				c.preparar(t, suj.ID)
			}
			idpMal.perder()

			rec := c.llamar(suj.ID)
			idpMal.recuperar()
			want := `"codigo":"` + c.codigo + `"`
			if rec.Code != c.status || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("respuesta %d %s; se esperaba %d con %s", rec.Code, rec.Body, c.status, want)
			}
			if n := idpMal.llamadas[c.op]; n != 1 {
				t.Errorf("intentos de %s = %d; se esperaba 1 (sin reintento)", c.op, n)
			}
			for _, q := range c.local {
				assertConteo(t, ctx, pool, q.n, q.sql, suj.ID)
			}
		})
	}
}

// idpPerdido es el doble en memoria con un modo "el usuario ya no existe en el
// IdP": mientras está activo, las operaciones sobre un `sub` responden
// ErrUsuarioNoEncontrado, como Cognito o Keycloak cuando lo borraron a mano.
// Cuenta los intentos de cada operación mientras está activo.
type idpPerdido struct {
	*memory.Provider
	activo   bool
	llamadas map[string]int
}

func (p *idpPerdido) perder()    { p.activo, p.llamadas = true, map[string]int{} }
func (p *idpPerdido) recuperar() { p.activo = false }

func (p *idpPerdido) noEncontrado(op string) error {
	if !p.activo {
		return nil
	}
	p.llamadas[op]++
	return fmt.Errorf("idp/prueba: %s: %w", op, idp.ErrUsuarioNoEncontrado)
}

func (p *idpPerdido) DeshabilitarUsuario(ctx context.Context, sub string) error {
	if err := p.noEncontrado("DeshabilitarUsuario"); err != nil {
		return err
	}
	return p.Provider.DeshabilitarUsuario(ctx, sub)
}

func (p *idpPerdido) HabilitarUsuario(ctx context.Context, sub string) error {
	if err := p.noEncontrado("HabilitarUsuario"); err != nil {
		return err
	}
	return p.Provider.HabilitarUsuario(ctx, sub)
}

func (p *idpPerdido) MoverDeGrupo(ctx context.Context, sub, anterior, nuevo string) error {
	if err := p.noEncontrado("MoverDeGrupo"); err != nil {
		return err
	}
	return p.Provider.MoverDeGrupo(ctx, sub, anterior, nuevo)
}

func (p *idpPerdido) ActualizarNombre(ctx context.Context, sub, nombre string) error {
	if err := p.noEncontrado("ActualizarNombre"); err != nil {
		return err
	}
	return p.Provider.ActualizarNombre(ctx, sub, nombre)
}
