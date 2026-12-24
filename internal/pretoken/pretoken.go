// Package pretoken compone los claims de AI27 en el trigger de pre-generación
// de token de Amazon Cognito (evento V2_0, E4-T9). Sustituye al client scope
// `ai27-claims` y a la extensión de Keycloak (E4-T2, ADR 16).
//
// Componer es una función pura: recibe el evento de Cognito y devuelve el mismo
// evento con la respuesta llena, o un error. Con error, Cognito no emite token
// (fallo cerrado). Corre igual en la emisión y en cada refresco: los claims se
// recalculan desde el usuario y sus grupos actuales, nunca se copian del token
// anterior (ADR 16).
//
// Solo el access token lleva los claims de AI27. El ID token no se toca:
// ningún servicio lo usa.
package pretoken

import (
	"errors"

	"github.com/AI27-Tech/pf-pkg-contracts/packages/api-client-go/roles"
	"github.com/AI27-Tech/pf-pkg-platform-go/auth"
	"github.com/aws/aws-lambda-go/events"

	"github.com/AI27-Tech/pf-svc-identidad/internal/claims"
)

// Evento es el evento V2_0 de pre-generación de token de Cognito.
type Evento = events.CognitoEventUserPoolsPreTokenGenV2_0

// Motivos de rechazo. El texto llega al log y, envuelto por Cognito, al que
// llamó a la API (UserLambdaValidationException): no lleva datos del usuario.
var (
	ErrVersion    = errors.New("pretoken: version de evento no atendida, se exige V2_0")
	ErrOrigen     = errors.New("pretoken: triggerSource no atendido")
	ErrSinCliente = errors.New("pretoken: evento sin callerContext.clientId")
	ErrSinTenant  = errors.New("pretoken: usuario sin custom:tenant_id")
	ErrRolNoUnico = errors.New("pretoken: el usuario debe estar en exactamente un grupo de rol")
	ErrSinSesion  = errors.New("pretoken: sin sesion_id en clientMetadata ni en custom:sesion_id")
)

const (
	// versionV2 es el valor de `version` que Cognito manda con el evento V2_0
	// (medido en el spike de E4-T8: la cadena "2").
	versionV2 = "2"

	scopePortal  = "ai27/portal"
	scopeInterno = "ai27/interno"
	// scopeAutoservicio deja al usuario editar sus atributos con su token
	// (UpdateUserAttributes); se suprime siempre.
	scopeAutoservicio = "aws.cognito.signin.user.admin"
)

// origenes son los triggerSource que emiten token para AI27. El primer acceso
// asistido (DEC-188 #3, NEW_PASSWORD_REQUIRED y luego MFA_SETUP) llega como
// TokenGeneration_Authentication (medido en el spike); NewPasswordChallenge se
// atiende para el cambio de contraseña temporal que termina sin reto de MFA.
// HostedAuth, ClientCredentials y AuthenticateDevice se rechazan: no hay login
// administrado, clientes de máquina ni dispositivos recordados.
var origenes = map[string]bool{
	"TokenGeneration_Authentication":       true,
	"TokenGeneration_RefreshTokens":        true,
	"TokenGeneration_NewPasswordChallenge": true,
}

// Componer llena la respuesta del evento con los claims y scopes de AI27, o
// devuelve el motivo del rechazo.
//
// Claims del access token: `tenant_id` (de custom:tenant_id), `rol` (el único
// grupo de rol), `audiencia` (derivada del rol, DEC-054), `sesion_id`
// (DEC-188 #1) y `aud` (el cliente de la sesión; Cognito no acepta otro valor).
// `audiencia`, `rol` y `tenant_id` nunca se leen de clientMetadata (P10).
func Componer(ev Evento) (Evento, error) {
	if ev.Version != versionV2 {
		return ev, ErrVersion
	}
	if !origenes[ev.TriggerSource] {
		return ev, ErrOrigen
	}
	clientID := ev.CallerContext.ClientID
	if clientID == "" {
		return ev, ErrSinCliente
	}
	req := ev.Request
	tenant := req.UserAttributes["custom:tenant_id"]
	if tenant == "" {
		return ev, ErrSinTenant
	}
	rol, err := rolUnico(req.GroupConfiguration.GroupsToOverride)
	if err != nil {
		return ev, err
	}
	// En la emisión identidad manda el sesion_id por clientMetadata; en el
	// refresco Cognito no manda clientMetadata y vale el atributo (DEC-188 #1).
	sesion := req.ClientMetadata["sesion_id"]
	if sesion == "" {
		sesion = req.UserAttributes["custom:sesion_id"]
	}
	if sesion == "" {
		return ev, ErrSinSesion
	}

	c := claims.Componer(claims.ModeloVigente{TenantID: tenant, Rol: rol})
	scope := scopeInterno
	if c.Audiencia == auth.AudienciaCliente {
		scope = scopePortal
	}
	ev.Response.ClaimsAndScopeOverrideDetails = events.ClaimsAndScopeOverrideDetailsV2_0{
		AccessTokenGeneration: events.AccessTokenGenerationV2_0{
			ClaimsToAddOrOverride: map[string]interface{}{
				"tenant_id": c.TenantID,
				"rol":       string(c.Rol),
				"audiencia": string(c.Audiencia),
				"sesion_id": sesion,
				"aud":       clientID,
			},
			ScopesToAdd:      []string{scope},
			ScopesToSuppress: []string{scopeAutoservicio},
		},
		// Los grupos no cambian: se devuelven los mismos que llegaron.
		GroupOverrideDetails: req.GroupConfiguration,
	}
	return ev, nil
}

// rolUnico devuelve el único grupo que es rol de AI27. Los grupos que no son
// rol se ignoran. Cero o más de un rol es rechazo (fallo cerrado mientras
// DEC-084 siga pendiente).
func rolUnico(grupos []string) (roles.Rol, error) {
	var rol roles.Rol
	n := 0
	for _, g := range grupos {
		if roles.EsRol(g) {
			rol = roles.Rol(g)
			n++
		}
	}
	if n != 1 {
		return "", ErrRolNoUnico
	}
	return rol, nil
}
