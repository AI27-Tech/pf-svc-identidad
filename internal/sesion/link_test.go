package sesion

import (
	"context"
	"errors"
	"testing"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp/memory"
)

// idpConLinker es un IdP de prueba que implementa idp.SesionLinker (como el
// adaptador de Cognito) y registra con qué valores se le llamó.
type idpConLinker struct {
	idp.IdentityProvider
	llamadas [][2]string
	err      error
}

func (f *idpConLinker) LinkSesion(_ context.Context, idpSessionID, sesionID string) error {
	f.llamadas = append(f.llamadas, [2]string{idpSessionID, sesionID})
	return f.err
}

func TestLinkSesionGuardaElSesionIDEnElIdP(t *testing.T) {
	f := &idpConLinker{IdentityProvider: memory.New()}
	e := &emissionSteps{s: &servicio{idp: f}}

	e.linkSesion(context.Background(), SesionRecord{SesionID: "ses-1", IdpSessionID: "usuario:tkn0000000000000000000000001"})

	if len(f.llamadas) != 1 || f.llamadas[0] != [2]string{"usuario:tkn0000000000000000000000001", "ses-1"} {
		t.Fatalf("LinkSesion debía llamarse una vez con (idp_session_id, sesion_id); llamadas: %v", f.llamadas)
	}
}

func TestLinkSesionSinIdpSessionIDNoLlama(t *testing.T) {
	f := &idpConLinker{IdentityProvider: memory.New()}
	e := &emissionSteps{s: &servicio{idp: f}}

	e.linkSesion(context.Background(), SesionRecord{SesionID: "ses-1"})

	if len(f.llamadas) != 0 {
		t.Fatalf("sin idp_session_id no hay sesión que asociar; llamadas: %v", f.llamadas)
	}
}

// Un fallo del IdP no se propaga: el login ya está registrado y el refresco
// fallará cerrado (DEC-188 #1). La prueba fija que linkSesion no entra en pánico
// ni bloquea; no devuelve error por diseño.
func TestLinkSesionFalloNoTumbaElLogin(t *testing.T) {
	f := &idpConLinker{IdentityProvider: memory.New(), err: errors.New("idp caído")}
	e := &emissionSteps{s: &servicio{idp: f}}

	e.linkSesion(context.Background(), SesionRecord{SesionID: "ses-1", IdpSessionID: "u:tkn0000000000000000000000001"})

	if len(f.llamadas) != 1 {
		t.Fatalf("esperaba un intento de LinkSesion, hubo %d", len(f.llamadas))
	}
}
