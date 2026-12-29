// Package cognito es la fachada pública del adaptador de Amazon Cognito del
// puerto idp.IdentityProvider (E4-T10). Igual que internal/idp/keycloak: no
// tiene lógica ni tipos del SDK de AWS; solo reexporta New, Probe, Config y el
// primer acceso asistido.
package cognito

import (
	"context"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
	impl "github.com/AI27-Tech/pf-svc-identidad/internal/idp/internal/cognito"
)

// Config reasigna el tipo Config del paquete interno.
type Config = impl.Config

// Interaccion es lo que el alta asistida le pide a la persona presente.
type Interaccion = impl.Interaccion

// ErrYaTieneTOTP indica que el usuario ya hizo su primer acceso.
var ErrYaTieneTOTP = impl.ErrYaTieneTOTP

// New crea el adaptador de Cognito. Implementa idp.IdentityProvider,
// idp.SesionLinker e idp.IdpAdmin (E4-T11).
func New(cfg Config) (idp.IdentityProvider, error) {
	return impl.New(cfg)
}

// Probe devuelve la función de alcanzabilidad del user pool para /ready/idp.
func Probe(cfg Config) (func(ctx context.Context) error, error) {
	return impl.NewProbe(cfg)
}

// AltaAsistida corre el primer acceso asistido del usuario (DEC-188 #3): fija
// su contraseña, da de alta su TOTP y revoca la sesión que resulta.
func AltaAsistida(ctx context.Context, cfg Config, usuario string, in Interaccion) error {
	a, err := impl.New(cfg)
	if err != nil {
		return err
	}
	return a.AltaAsistida(ctx, usuario, in)
}
