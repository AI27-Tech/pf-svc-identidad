// Package cognito es la fachada pública del adaptador de Amazon Cognito del
// puerto idp.IdentityProvider (E4-T10). Igual que internal/idp/keycloak: no
// tiene lógica ni tipos del SDK de AWS; solo reexporta New, Probe y Config.
package cognito

import (
	"context"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
	impl "github.com/AI27-Tech/pf-svc-identidad/internal/idp/internal/cognito"
)

// Config reasigna el tipo Config del paquete interno.
type Config = impl.Config

// New crea el adaptador de Cognito. Implementa idp.IdentityProvider e
// idp.SesionLinker; IdpAdmin llega en E4-T11.
func New(cfg Config) (idp.IdentityProvider, error) {
	return impl.New(cfg)
}

// Probe devuelve la función de alcanzabilidad del user pool para /ready/idp.
func Probe(cfg Config) (func(ctx context.Context) error, error) {
	return impl.NewProbe(cfg)
}
