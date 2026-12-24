package cognito

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	cip "github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"
	"github.com/google/uuid"
)

// Primer acceso asistido (DEC-188 #3, temporal hasta DEC-076): un
// administrador acompaña al usuario nuevo a fijar su contraseña y dar de alta
// su TOTP. Es el flujo medido en el spike de E4-T8 (fila 12 de
// verificacion-dev.md). `AssociateSoftwareToken` necesita la sesión del reto
// MFA_SETUP del propio usuario, por eso no basta con la API de administración.

// emisorTOTP es el nombre que la app autenticadora muestra junto a la cuenta.
const emisorTOTP = "Argos"

// ErrYaTieneTOTP indica que el usuario ya dio de alta su TOTP: el alta asistida
// es solo para el primer acceso y no cambia la contraseña de nadie más.
var ErrYaTieneTOTP = errors.New("idp/cognito: el usuario ya tiene TOTP; el alta asistida es solo para el primer acceso")

// Interaccion es lo que el alta asistida le pide a la persona presente. La
// implementa la herramienta de terminal; las pruebas, un doble.
type Interaccion interface {
	// ContrasenaNueva pide la contraseña definitiva del usuario.
	ContrasenaNueva() (string, error)
	// MostrarTOTP muestra el secreto y la URI otpauth:// para la app
	// autenticadora. Es el único lugar por donde sale el secreto.
	MostrarTOTP(secreto, uri string) error
	// CodigoTOTP pide el primer código que genera la app.
	CodigoTOTP() (string, error)
}

// AltaAsistida corre el primer acceso del usuario:
//  1. comprueba que existe, está habilitado y no tiene TOTP (la marca la deja
//     el paso 3 con AdminSetUserMFAPreference);
//  2. fija una contraseña temporal nueva (AdminSetUserPassword, Permanent=false),
//     porque la de CrearUsuario no se devuelve;
//  3. AdminInitiateAuth → NEW_PASSWORD_REQUIRED con la contraseña del usuario →
//     MFA_SETUP → AssociateSoftwareToken → VerifySoftwareToken con el código →
//     marca del TOTP como preferido → respuesta a MFA_SETUP con un `sesion_id`;
//  4. revoca la sesión que resulta: la herramienta no deja sesiones vivas.
//
// Si falla a medias se puede volver a correr: mientras el TOTP no quede
// verificado, el paso 1 lo deja pasar y el paso 2 reinicia la contraseña. Si
// falló solo la marca, la corrida siguiente llega al reto SOFTWARE_TOKEN_MFA y
// la escribe ahí.
// Ningún error lleva contraseñas, códigos ni tokens.
func (a *adapter) AltaAsistida(ctx context.Context, usuario string, in Interaccion) error {
	pool, cliente := aws.String(a.cfg.UserPoolID), aws.String(a.cfg.ClientID)

	u, err := a.api.AdminGetUser(ctx, &cip.AdminGetUserInput{UserPoolId: pool, Username: aws.String(usuario)})
	if err != nil {
		return fmt.Errorf("leer usuario: %w", err)
	}
	if !u.Enabled {
		return errors.New("idp/cognito: el usuario está deshabilitado")
	}
	if slices.Contains(u.UserMFASettingList, string(types.ChallengeNameTypeSoftwareTokenMfa)) {
		return ErrYaTieneTOTP
	}

	temporal := contrasenaTemporal()
	if _, err := a.api.AdminSetUserPassword(ctx, &cip.AdminSetUserPasswordInput{
		UserPoolId: pool, Username: aws.String(usuario), Password: aws.String(temporal), Permanent: false,
	}); err != nil {
		return fmt.Errorf("fijar contraseña temporal: %w", err)
	}
	ini, err := a.api.AdminInitiateAuth(ctx, &cip.AdminInitiateAuthInput{
		UserPoolId: pool, ClientId: cliente, AuthFlow: types.AuthFlowTypeAdminUserPasswordAuth,
		AuthParameters: map[string]string{"USERNAME": usuario, "PASSWORD": temporal},
	})
	if err != nil {
		return fmt.Errorf("iniciar sesión con la temporal: %w", err)
	}
	if ini.ChallengeName != types.ChallengeNameTypeNewPasswordRequired {
		return fmt.Errorf("idp/cognito: se esperaba el reto NEW_PASSWORD_REQUIRED y llegó %q", ini.ChallengeName)
	}
	if u := ini.ChallengeParameters["USER_ID_FOR_SRP"]; u != "" {
		usuario = u // con alias, el username canónico
	}

	nueva, err := in.ContrasenaNueva()
	if err != nil {
		return err
	}
	r, err := a.api.AdminRespondToAuthChallenge(ctx, &cip.AdminRespondToAuthChallengeInput{
		UserPoolId: pool, ClientId: cliente, ChallengeName: types.ChallengeNameTypeNewPasswordRequired, Session: ini.Session,
		ChallengeResponses: map[string]string{"USERNAME": usuario, "NEW_PASSWORD": nueva},
	})
	if err != nil {
		return fmt.Errorf("fijar la contraseña nueva: %w", err)
	}
	if r.ChallengeName == types.ChallengeNameTypeSoftwareTokenMfa {
		// Tenía TOTP sin la marca del paso 1: dado de alta por otra vía, o una
		// corrida anterior falló al marcarlo. Se marca aquí para que la
		// siguiente corrida se detenga en el paso 1 y no vuelva a cambiar la
		// contraseña.
		if err := a.marcarTOTP(ctx, usuario); err != nil {
			return fmt.Errorf("el usuario ya tenía TOTP y su contraseña quedó como la que acaba de escribir, pero no se pudo marcar el TOTP como preferido: %w", err)
		}
		return errors.New("idp/cognito: el usuario ya tenía TOTP; quedó marcado como preferido, su contraseña quedó como la que acaba de escribir y ya puede iniciar sesión")
	}
	if r.ChallengeName != types.ChallengeNameTypeMfaSetup {
		return fmt.Errorf("idp/cognito: se esperaba el reto MFA_SETUP y llegó %q", r.ChallengeName)
	}

	asoc, err := a.api.AssociateSoftwareToken(ctx, &cip.AssociateSoftwareTokenInput{Session: r.Session})
	if err != nil {
		return fmt.Errorf("generar el secreto TOTP: %w", err)
	}
	secreto := aws.ToString(asoc.SecretCode)
	if err := in.MostrarTOTP(secreto, uriTOTP(usuario, secreto)); err != nil {
		return err
	}
	codigo, err := in.CodigoTOTP()
	if err != nil {
		return err
	}
	v, err := a.api.VerifySoftwareToken(ctx, &cip.VerifySoftwareTokenInput{
		Session: asoc.Session, UserCode: aws.String(codigo), FriendlyDeviceName: aws.String(emisorTOTP),
	})
	if err != nil {
		return fmt.Errorf("verificar el código TOTP: %w", err)
	}
	if v.Status != types.VerifySoftwareTokenResponseTypeSuccess {
		return fmt.Errorf("idp/cognito: Cognito no aceptó el código TOTP (%s)", v.Status)
	}
	// Con el MFA del pool en ON, un TOTP verificado NO aparece en
	// UserMFASettingList (medido en E4-T11). Marcarlo como preferido es lo que
	// deja la huella que el paso 1 revisa en la siguiente corrida.
	if err := a.marcarTOTP(ctx, usuario); err != nil {
		return fmt.Errorf("el TOTP quedó verificado, pero no se pudo marcar como preferido: %w", err)
	}

	// El trigger exige un `sesion_id` para emitir. Uno desechable basta: la
	// sesión se revoca enseguida y no existe en la tabla `sesion`.
	fin, err := a.api.AdminRespondToAuthChallenge(ctx, &cip.AdminRespondToAuthChallengeInput{
		UserPoolId: pool, ClientId: cliente, ChallengeName: types.ChallengeNameTypeMfaSetup, Session: v.Session,
		ChallengeResponses: map[string]string{"USERNAME": usuario},
		ClientMetadata:     map[string]string{"sesion_id": "alta-asistida-" + uuid.NewString()},
	})
	if err != nil {
		return fmt.Errorf("completar MFA_SETUP: %w", err)
	}
	tok, err := a.token(ctx, fin.AuthenticationResult, "")
	if err != nil {
		return fmt.Errorf("el TOTP quedó dado de alta, pero no se pudo leer la sesión para revocarla: %w", err)
	}
	if err := a.Revoke(ctx, tok.IdpSessionID); err != nil {
		return fmt.Errorf("el TOTP quedó dado de alta, pero no se pudo revocar la sesión de la herramienta: %w", err)
	}
	return nil
}

// marcarTOTP deja el TOTP como preferido con AdminSetUserMFAPreference. Es la
// marca que el paso 1 de AltaAsistida revisa en UserMFASettingList.
func (a *adapter) marcarTOTP(ctx context.Context, usuario string) error {
	_, err := a.api.AdminSetUserMFAPreference(ctx, &cip.AdminSetUserMFAPreferenceInput{
		UserPoolId: aws.String(a.cfg.UserPoolID), Username: aws.String(usuario),
		SoftwareTokenMfaSettings: &types.SoftwareTokenMfaSettingsType{Enabled: true, PreferredMfa: true},
	})
	return err
}

// uriTOTP arma la URI `otpauth://totp/<emisor>:<usuario>?secret=…&issuer=…`
// que leen las apps autenticadoras (formato Key URI de Google Authenticator).
func uriTOTP(usuario, secreto string) string {
	q := url.Values{"secret": {secreto}, "issuer": {emisorTOTP}}
	return "otpauth://totp/" + url.PathEscape(emisorTOTP+":"+usuario) + "?" + q.Encode()
}
