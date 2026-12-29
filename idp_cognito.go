// idp_cognito.go es la puerta pública para que la raíz de composición (core)
// construya el adaptador de Amazon Cognito (E4-T10), por la misma razón que
// idp_keycloak.go: core no puede importar internal/. No conoce el SDK de AWS;
// solo delega en la fachada interna.
package identidad

import (
	"context"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp/cognito"
)

// IDPCognitoConfig es la configuración del adaptador de Cognito
// (IDENTIDAD_COGNITO_*). idpconfig.Cargar la arma desde el entorno.
type IDPCognitoConfig = cognito.Config

// NewIDPCognito construye el adaptador de Cognito como el IdentityProvider que
// Deps.IDP exige. No lee entorno salvo la configuración de AWS del SDK
// (credenciales del rol de la tarea y, si falta en la config, la región).
func NewIDPCognito(cfg IDPCognitoConfig) (IdentityProvider, error) {
	return cognito.New(cfg)
}

// ProbeIDPCognito devuelve la función de alcanzabilidad del user pool, para
// montarla en /ready/idp sin bloquear el /ready principal.
func ProbeIDPCognito(cfg IDPCognitoConfig) (func(ctx context.Context) error, error) {
	return cognito.Probe(cfg)
}
