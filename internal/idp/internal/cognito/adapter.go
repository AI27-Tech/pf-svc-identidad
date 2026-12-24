package cognito

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	cip "github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

// atributoSesionID es el atributo del usuario del que el trigger lee el
// `sesion_id` en el refresco (DEC-188 #1).
const atributoSesionID = "custom:sesion_id"

// api es lo mínimo del cliente de Cognito que usa el adaptador. Existe para
// poder probar la clasificación y el armado de las llamadas con un falso.
type api interface {
	AdminInitiateAuth(ctx context.Context, in *cip.AdminInitiateAuthInput, optFns ...func(*cip.Options)) (*cip.AdminInitiateAuthOutput, error)
	AdminRespondToAuthChallenge(ctx context.Context, in *cip.AdminRespondToAuthChallengeInput, optFns ...func(*cip.Options)) (*cip.AdminRespondToAuthChallengeOutput, error)
	AdminRevokeUserSession(ctx context.Context, in *cip.AdminRevokeUserSessionInput, optFns ...func(*cip.Options)) (*cip.AdminRevokeUserSessionOutput, error)
	AdminUpdateUserAttributes(ctx context.Context, in *cip.AdminUpdateUserAttributesInput, optFns ...func(*cip.Options)) (*cip.AdminUpdateUserAttributesOutput, error)

	// Administración de usuarios (E4-T11).
	AdminCreateUser(ctx context.Context, in *cip.AdminCreateUserInput, optFns ...func(*cip.Options)) (*cip.AdminCreateUserOutput, error)
	AdminGetUser(ctx context.Context, in *cip.AdminGetUserInput, optFns ...func(*cip.Options)) (*cip.AdminGetUserOutput, error)
	AdminListGroupsForUser(ctx context.Context, in *cip.AdminListGroupsForUserInput, optFns ...func(*cip.Options)) (*cip.AdminListGroupsForUserOutput, error)
	AdminAddUserToGroup(ctx context.Context, in *cip.AdminAddUserToGroupInput, optFns ...func(*cip.Options)) (*cip.AdminAddUserToGroupOutput, error)
	AdminRemoveUserFromGroup(ctx context.Context, in *cip.AdminRemoveUserFromGroupInput, optFns ...func(*cip.Options)) (*cip.AdminRemoveUserFromGroupOutput, error)
	AdminDisableUser(ctx context.Context, in *cip.AdminDisableUserInput, optFns ...func(*cip.Options)) (*cip.AdminDisableUserOutput, error)
	AdminEnableUser(ctx context.Context, in *cip.AdminEnableUserInput, optFns ...func(*cip.Options)) (*cip.AdminEnableUserOutput, error)
	ListUsers(ctx context.Context, in *cip.ListUsersInput, optFns ...func(*cip.Options)) (*cip.ListUsersOutput, error)

	// Primer acceso asistido (DEC-188 #3).
	AdminSetUserPassword(ctx context.Context, in *cip.AdminSetUserPasswordInput, optFns ...func(*cip.Options)) (*cip.AdminSetUserPasswordOutput, error)
	AssociateSoftwareToken(ctx context.Context, in *cip.AssociateSoftwareTokenInput, optFns ...func(*cip.Options)) (*cip.AssociateSoftwareTokenOutput, error)
	VerifySoftwareToken(ctx context.Context, in *cip.VerifySoftwareTokenInput, optFns ...func(*cip.Options)) (*cip.VerifySoftwareTokenOutput, error)
	AdminSetUserMFAPreference(ctx context.Context, in *cip.AdminSetUserMFAPreferenceInput, optFns ...func(*cip.Options)) (*cip.AdminSetUserMFAPreferenceOutput, error)
}

// adapter implementa idp.IdentityProvider, idp.SesionLinker e idp.IdpAdmin
// contra Cognito.
type adapter struct {
	cfg Config
	api api
	tel *telemetria
	now func() time.Time
}

var (
	_ idp.IdentityProvider = (*adapter)(nil)
	_ idp.SesionLinker     = (*adapter)(nil)
	_ idp.IdpAdmin         = (*adapter)(nil)
)

// New crea el adaptador. Valida la configuración y carga la de AWS (cadena de
// credenciales por omisión: en ECS, el rol de la tarea). No hace llamadas de red:
// el SDK resuelve las credenciales en la primera operación.
func New(cfg Config) (*adapter, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	awsCfg, err := cargarAWS(cfg)
	if err != nil {
		return nil, err
	}
	return newAdapter(cfg, cip.NewFromConfig(awsCfg)), nil
}

func newAdapter(cfg Config, c api) *adapter {
	return &adapter{cfg: cfg, api: c, tel: nuevaTelemetria(cfg.MeterProvider), now: time.Now}
}

// cargarAWS carga la configuración de AWS del entorno, con la región de la
// Config si viene. Sin región en ninguno de los dos, falla al arrancar.
func cargarAWS(cfg Config) (aws.Config, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if cfg.Region != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.Region))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background(), opts...)
	if err != nil {
		return aws.Config{}, fmt.Errorf("idp/cognito: configuración de AWS: %w", err)
	}
	if awsCfg.Region == "" {
		return aws.Config{}, fmt.Errorf("idp/cognito: configuración incompleta o inválida: [Region]")
	}
	return awsCfg, nil
}

// ejecutar corre una operación con su presupuesto de tiempo, la clasifica en
// una sola categoría, la mide y devuelve el error del puerto.
func (a *adapter) ejecutar(ctx context.Context, op string, fn func(context.Context) error) error {
	inicio := a.now()
	spanCtx, span := a.tel.iniciarSpan(ctx, op)
	callCtx, cancel := context.WithTimeout(spanCtx, a.cfg.Timeout)
	defer cancel()

	cat, c := classify(op, ctx, callCtx, fn(callCtx))
	a.tel.record(spanCtx, span, op, cat, c, inicio)
	return errorDe(op, cat, ctx.Err())
}

// Issue emite la sesión en dos pasos medidos en E4-T8:
//  1. AdminInitiateAuth con ADMIN_USER_PASSWORD_AUTH, que debe responder el reto
//     SOFTWARE_TOKEN_MFA;
//  2. AdminRespondToAuthChallenge con el código y ClientMetadata={sesion_id}, que
//     es la única llamada desde la que el trigger recibe el `sesion_id` (DEC-188 #1).
//
// Cualquier otro reto (NEW_PASSWORD_REQUIRED, MFA_SETUP) o una emisión sin reto
// (pool sin MFA) es ErrCredencialInvalida: el primer acceso es asistido y va en
// E4-T11 (DEC-188 #3). El motivo queda en el log, sin datos del usuario.
func (a *adapter) Issue(ctx context.Context, cred idp.Credentials, sesionID string) (idp.Token, error) {
	var tok idp.Token
	err := a.ejecutar(ctx, opIssue, func(ctx context.Context) (err error) {
		tok, err = a.issue(ctx, cred, sesionID)
		return err
	})
	if err != nil {
		return idp.Token{}, err
	}
	return tok, nil
}

func (a *adapter) issue(ctx context.Context, cred idp.Credentials, sesionID string) (idp.Token, error) {
	// Sin segundo factor no hay emisión (DEC-095). Sin `sesion_id` el trigger
	// tomaría el del atributo, que es de la sesión anterior: falla cerrado.
	if cred.Usuario == "" || cred.Contrasena == "" || cred.SegundoFactor == "" || sesionID == "" {
		return idp.Token{}, fallo{cat: credencialInvalida}
	}
	ini, err := a.api.AdminInitiateAuth(ctx, &cip.AdminInitiateAuthInput{
		UserPoolId:     aws.String(a.cfg.UserPoolID),
		ClientId:       aws.String(a.cfg.ClientID),
		AuthFlow:       types.AuthFlowTypeAdminUserPasswordAuth,
		AuthParameters: map[string]string{"USERNAME": cred.Usuario, "PASSWORD": cred.Contrasena},
	})
	if err != nil {
		return idp.Token{}, err
	}
	if ini.ChallengeName != types.ChallengeNameTypeSoftwareTokenMfa {
		slog.WarnContext(ctx, "idp/cognito: emisión rechazada: Cognito no pidió el código TOTP", "reto", string(ini.ChallengeName))
		return idp.Token{}, fallo{cat: credencialInvalida}
	}
	// Con alias (correo), USER_ID_FOR_SRP trae el username canónico.
	usuario := cred.Usuario
	if u := ini.ChallengeParameters["USER_ID_FOR_SRP"]; u != "" {
		usuario = u
	}
	resp, err := a.api.AdminRespondToAuthChallenge(ctx, &cip.AdminRespondToAuthChallengeInput{
		UserPoolId:         aws.String(a.cfg.UserPoolID),
		ClientId:           aws.String(a.cfg.ClientID),
		ChallengeName:      types.ChallengeNameTypeSoftwareTokenMfa,
		Session:            ini.Session,
		ChallengeResponses: map[string]string{"USERNAME": usuario, "SOFTWARE_TOKEN_MFA_CODE": cred.SegundoFactor},
		ClientMetadata:     map[string]string{"sesion_id": sesionID},
	})
	if err != nil {
		return idp.Token{}, err
	}
	if resp.ChallengeName != "" {
		slog.WarnContext(ctx, "idp/cognito: emisión rechazada: reto adicional después del TOTP", "reto", string(resp.ChallengeName))
		return idp.Token{}, fallo{cat: credencialInvalida}
	}
	return a.token(ctx, resp.AuthenticationResult, "")
}

// Refresh renueva con REFRESH_TOKEN_AUTH. Cognito no rota el refresh token
// (medido en E4-T8), así que se devuelve el mismo que llegó. El `sesion_id` del
// token nuevo lo pone el trigger desde `custom:sesion_id` (DEC-188 #1).
func (a *adapter) Refresh(ctx context.Context, refreshToken string) (idp.Token, error) {
	var tok idp.Token
	err := a.ejecutar(ctx, opRefresh, func(ctx context.Context) error {
		if refreshToken == "" {
			return fallo{cat: refreshInvalido}
		}
		out, err := a.api.AdminInitiateAuth(ctx, &cip.AdminInitiateAuthInput{
			UserPoolId:     aws.String(a.cfg.UserPoolID),
			ClientId:       aws.String(a.cfg.ClientID),
			AuthFlow:       types.AuthFlowTypeRefreshTokenAuth,
			AuthParameters: map[string]string{"REFRESH_TOKEN": refreshToken},
		})
		if err != nil {
			return err
		}
		tok, err = a.token(ctx, out.AuthenticationResult, refreshToken)
		return err
	})
	if err != nil {
		return idp.Token{}, err
	}
	return tok, nil
}

// token arma el idp.Token desde la respuesta de Cognito. El IdpSessionID sale
// del `username` y el `sid` del access token. Sin `sid` (seguimiento de sesiones
// apagado en el pool) no se podría revocar, así que no se entrega token.
func (a *adapter) token(ctx context.Context, res *types.AuthenticationResultType, refreshPrevio string) (idp.Token, error) {
	if res == nil || aws.ToString(res.AccessToken) == "" || res.ExpiresIn <= 0 {
		return idp.Token{}, fallo{cat: proveedorNoDisponible, causa: causaCuerpoInv}
	}
	c, err := leerClaimsSesion(*res.AccessToken)
	if err != nil {
		return idp.Token{}, fallo{cat: proveedorNoDisponible, causa: causaCuerpoInv}
	}
	idpSessionID, err := encodeIdpSessionID(c.Username, c.Sid)
	if err != nil {
		slog.ErrorContext(ctx, "idp/cognito: el access token no trae sid o username válidos; ¿el pool tiene el seguimiento de sesiones encendido?")
		return idp.Token{}, fallo{cat: proveedorNoDisponible, causa: causaCuerpoInv}
	}
	refresh := refreshPrevio
	if r := aws.ToString(res.RefreshToken); r != "" {
		refresh = r
	}
	return idp.Token{
		AccessToken:  *res.AccessToken,
		RefreshToken: refresh,
		ExpiraEn:     a.now().UTC().Add(time.Duration(res.ExpiresIn) * time.Second),
		IdpSessionID: idpSessionID,
	}, nil
}

// Revoke termina la sesión en Cognito con AdminRevokeUserSession (paso 2 de la
// revocación, ADR 26). Es idempotente: una sesión que ya no existe cuenta como
// éxito (medido en E4-T8). Un IdpSessionID que este adaptador no emitió (por
// ejemplo, el `session_state` de Keycloak de una fila anterior al cambio de IdP)
// no tiene sesión en Cognito que revocar: también es éxito, con aviso en el log.
func (a *adapter) Revoke(ctx context.Context, idpSessionID string) error {
	return a.ejecutar(ctx, opRevoke, func(ctx context.Context) error {
		usuario, sid, err := parseIdpSessionID(idpSessionID)
		if err != nil {
			slog.WarnContext(ctx, "idp/cognito: Revoke con un idp_session_id que no es de Cognito; no hay sesión que revocar")
			return nil
		}
		_, err = a.api.AdminRevokeUserSession(ctx, &cip.AdminRevokeUserSessionInput{
			UserPoolId: aws.String(a.cfg.UserPoolID),
			Username:   aws.String(usuario),
			SessionId:  aws.String(sid),
		})
		return err
	})
}

// LinkSesion escribe el `sesion_id` en el atributo `custom:sesion_id` del
// usuario de la sesión, con AdminUpdateUserAttributes (DEC-188 #1). Con una sola
// sesión viva por usuario (DEC-188 #4, DEC-138) el atributo identifica la sesión
// vigente. Cualquier error es ErrProveedorNoDisponible.
func (a *adapter) LinkSesion(ctx context.Context, idpSessionID, sesionID string) error {
	return a.ejecutar(ctx, opLinkSesion, func(ctx context.Context) error {
		usuario, _, err := parseIdpSessionID(idpSessionID)
		if err != nil || sesionID == "" {
			return fallo{cat: proveedorNoDisponible, causa: causaCuerpoInv}
		}
		_, err = a.api.AdminUpdateUserAttributes(ctx, &cip.AdminUpdateUserAttributesInput{
			UserPoolId:     aws.String(a.cfg.UserPoolID),
			Username:       aws.String(usuario),
			UserAttributes: []types.AttributeType{{Name: aws.String(atributoSesionID), Value: aws.String(sesionID)}},
		})
		return err
	})
}
