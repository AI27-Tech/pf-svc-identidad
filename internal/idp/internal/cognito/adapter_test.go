package cognito

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cip "github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

// cognitoFalso es un cliente de Cognito en memoria: devuelve lo configurado y
// guarda las entradas que recibió.
type cognitoFalso struct {
	api // las operaciones de administración no se usan aquí; llamarlas entra en pánico

	iniciar    []*cip.AdminInitiateAuthInput
	responder  []*cip.AdminRespondToAuthChallengeInput
	revocar    []*cip.AdminRevokeUserSessionInput
	actualizar []*cip.AdminUpdateUserAttributesInput

	outIniciar   *cip.AdminInitiateAuthOutput
	errIniciar   error
	outResponder *cip.AdminRespondToAuthChallengeOutput
	errRevocar   error
}

func (f *cognitoFalso) AdminInitiateAuth(_ context.Context, in *cip.AdminInitiateAuthInput, _ ...func(*cip.Options)) (*cip.AdminInitiateAuthOutput, error) {
	f.iniciar = append(f.iniciar, in)
	return f.outIniciar, f.errIniciar
}

func (f *cognitoFalso) AdminRespondToAuthChallenge(_ context.Context, in *cip.AdminRespondToAuthChallengeInput, _ ...func(*cip.Options)) (*cip.AdminRespondToAuthChallengeOutput, error) {
	f.responder = append(f.responder, in)
	return f.outResponder, nil
}

func (f *cognitoFalso) AdminRevokeUserSession(_ context.Context, in *cip.AdminRevokeUserSessionInput, _ ...func(*cip.Options)) (*cip.AdminRevokeUserSessionOutput, error) {
	f.revocar = append(f.revocar, in)
	return &cip.AdminRevokeUserSessionOutput{}, f.errRevocar
}

func (f *cognitoFalso) AdminUpdateUserAttributes(_ context.Context, in *cip.AdminUpdateUserAttributesInput, _ ...func(*cip.Options)) (*cip.AdminUpdateUserAttributesOutput, error) {
	f.actualizar = append(f.actualizar, in)
	return &cip.AdminUpdateUserAttributesOutput{}, nil
}

var (
	accessConSid = jwtDePrueba(`{"sid":"` + sidDePrueba + `","username":"spike-alta3"}`)
	ahora        = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	credPrueba   = idp.Credentials{Usuario: "Spike-Alta3", Contrasena: "c", SegundoFactor: "123456"}
)

func adaptadorDePrueba(f *cognitoFalso) *adapter {
	a := newAdapter(Config{UserPoolID: "us-east-1_pool", ClientID: "cliente", Timeout: time.Second}, f)
	a.now = func() time.Time { return ahora }
	return a
}

func retoTOTP() *cip.AdminInitiateAuthOutput {
	return &cip.AdminInitiateAuthOutput{
		ChallengeName:       types.ChallengeNameTypeSoftwareTokenMfa,
		Session:             aws.String("sesion-del-reto"),
		ChallengeParameters: map[string]string{"USER_ID_FOR_SRP": "spike-alta3"},
	}
}

func tokens(refresh *string) *types.AuthenticationResultType {
	return &types.AuthenticationResultType{AccessToken: aws.String(accessConSid), RefreshToken: refresh, ExpiresIn: 3600}
}

func TestIssueEmiteConElRetoTOTPYMandaElSesionID(t *testing.T) {
	f := &cognitoFalso{
		outIniciar:   retoTOTP(),
		outResponder: &cip.AdminRespondToAuthChallengeOutput{AuthenticationResult: tokens(aws.String("refresh-1"))},
	}
	tok, err := adaptadorDePrueba(f).Issue(context.Background(), credPrueba, "ses-ai27")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	want := idp.Token{AccessToken: accessConSid, RefreshToken: "refresh-1", ExpiraEn: ahora.Add(time.Hour), IdpSessionID: "spike-alta3:" + sidDePrueba}
	if tok != want {
		t.Errorf("token = %+v, se esperaba %+v", tok, want)
	}
	ini := f.iniciar[0]
	if ini.AuthFlow != types.AuthFlowTypeAdminUserPasswordAuth || ini.AuthParameters["USERNAME"] != "Spike-Alta3" || ini.ClientMetadata != nil {
		t.Errorf("AdminInitiateAuth mal armado: %+v", ini)
	}
	r := f.responder[0]
	if r.ChallengeName != types.ChallengeNameTypeSoftwareTokenMfa || aws.ToString(r.Session) != "sesion-del-reto" {
		t.Errorf("reto mal respondido: %+v", r)
	}
	if r.ChallengeResponses["SOFTWARE_TOKEN_MFA_CODE"] != "123456" || r.ChallengeResponses["USERNAME"] != "spike-alta3" {
		t.Errorf("ChallengeResponses = %v", r.ChallengeResponses)
	}
	if r.ClientMetadata["sesion_id"] != "ses-ai27" || len(r.ClientMetadata) != 1 {
		t.Errorf("ClientMetadata = %v, se esperaba solo sesion_id", r.ClientMetadata)
	}
}

func TestIssueRetoNoSoportadoEsCredencialInvalida(t *testing.T) {
	for _, reto := range []types.ChallengeNameType{types.ChallengeNameTypeNewPasswordRequired, types.ChallengeNameTypeMfaSetup, ""} {
		f := &cognitoFalso{outIniciar: &cip.AdminInitiateAuthOutput{ChallengeName: reto, AuthenticationResult: tokens(nil)}}
		tok, err := adaptadorDePrueba(f).Issue(context.Background(), credPrueba, "ses")
		if !errors.Is(err, idp.ErrCredencialInvalida) || tok != (idp.Token{}) {
			t.Errorf("reto %q: esperaba ErrCredencialInvalida y Token cero, obtuvo %v %+v", reto, err, tok)
		}
		if len(f.responder) != 0 {
			t.Errorf("reto %q: no debía responder ningún reto", reto)
		}
	}
}

func TestIssueSinFactorOSinSesionIDNoLlamaACognito(t *testing.T) {
	casos := map[string]struct {
		cred     idp.Credentials
		sesionID string
	}{
		"sin segundo factor": {idp.Credentials{Usuario: "u", Contrasena: "c"}, "ses"},
		"sin contraseña":     {idp.Credentials{Usuario: "u", SegundoFactor: "1"}, "ses"},
		"sin usuario":        {idp.Credentials{Contrasena: "c", SegundoFactor: "1"}, "ses"},
		"sin sesion_id":      {credPrueba, ""},
	}
	for nombre, c := range casos {
		f := &cognitoFalso{}
		_, err := adaptadorDePrueba(f).Issue(context.Background(), c.cred, c.sesionID)
		if !errors.Is(err, idp.ErrCredencialInvalida) {
			t.Errorf("%s: esperaba ErrCredencialInvalida, obtuvo %v", nombre, err)
		}
		if len(f.iniciar) != 0 {
			t.Errorf("%s: no debía llamar a Cognito", nombre)
		}
	}
}

func TestIssueSinSidEsProveedorNoDisponible(t *testing.T) {
	f := &cognitoFalso{
		outIniciar: retoTOTP(),
		outResponder: &cip.AdminRespondToAuthChallengeOutput{AuthenticationResult: &types.AuthenticationResultType{
			AccessToken: aws.String(jwtDePrueba(`{"username":"spike-alta3"}`)), ExpiresIn: 3600,
		}},
	}
	_, err := adaptadorDePrueba(f).Issue(context.Background(), credPrueba, "ses")
	if !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("sin sid (seguimiento de sesiones apagado) esperaba ErrProveedorNoDisponible, obtuvo %v", err)
	}
}

func TestRefreshConservaElRefreshQueLlego(t *testing.T) {
	f := &cognitoFalso{outIniciar: &cip.AdminInitiateAuthOutput{AuthenticationResult: tokens(nil)}}
	tok, err := adaptadorDePrueba(f).Refresh(context.Background(), "refresh-original")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if tok.RefreshToken != "refresh-original" || tok.IdpSessionID != "spike-alta3:"+sidDePrueba {
		t.Errorf("token = %+v", tok)
	}
	if in := f.iniciar[0]; in.AuthFlow != types.AuthFlowTypeRefreshTokenAuth || in.AuthParameters["REFRESH_TOKEN"] != "refresh-original" {
		t.Errorf("AdminInitiateAuth mal armado: %+v", in)
	}
}

func TestRefreshInvalido(t *testing.T) {
	f := &cognitoFalso{errIniciar: errAPI("NotAuthorizedException")}
	if _, err := adaptadorDePrueba(f).Refresh(context.Background(), "basura"); !errors.Is(err, idp.ErrRefreshInvalido) {
		t.Errorf("esperaba ErrRefreshInvalido, obtuvo %v", err)
	}
	if _, err := adaptadorDePrueba(&cognitoFalso{}).Refresh(context.Background(), ""); !errors.Is(err, idp.ErrRefreshInvalido) {
		t.Errorf("refresh vacío: esperaba ErrRefreshInvalido, obtuvo %v", err)
	}
}

func TestRevokeUsaUsernameYSidYEsIdempotente(t *testing.T) {
	f := &cognitoFalso{errRevocar: errAPI("ResourceNotFoundException")}
	if err := adaptadorDePrueba(f).Revoke(context.Background(), "spike-alta3:"+sidDePrueba); err != nil {
		t.Fatalf("Revoke de una sesión que ya no existe debía ser éxito, obtuvo %v", err)
	}
	in := f.revocar[0]
	if aws.ToString(in.Username) != "spike-alta3" || aws.ToString(in.SessionId) != sidDePrueba || aws.ToString(in.UserPoolId) != "us-east-1_pool" {
		t.Errorf("AdminRevokeUserSession mal armado: %+v", in)
	}
}

func TestRevokeIdNoDeCognitoEsExitoSinLlamar(t *testing.T) {
	f := &cognitoFalso{}
	if err := adaptadorDePrueba(f).Revoke(context.Background(), "sesion-de-prueba"); err != nil {
		t.Fatalf("esperaba éxito, obtuvo %v", err)
	}
	if len(f.revocar) != 0 {
		t.Error("no debía llamar a Cognito con un id que no es suyo")
	}
}

func TestRevokeFalloDeCognitoEsProveedorNoDisponible(t *testing.T) {
	f := &cognitoFalso{errRevocar: errAPI("TooManyRequestsException")}
	if err := adaptadorDePrueba(f).Revoke(context.Background(), "u:"+sidDePrueba); !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("esperaba ErrProveedorNoDisponible, obtuvo %v", err)
	}
}

func TestLinkSesionEscribeElAtributo(t *testing.T) {
	f := &cognitoFalso{}
	if err := adaptadorDePrueba(f).LinkSesion(context.Background(), "spike-alta3:"+sidDePrueba, "ses-ai27"); err != nil {
		t.Fatalf("LinkSesion: %v", err)
	}
	in := f.actualizar[0]
	if aws.ToString(in.Username) != "spike-alta3" || len(in.UserAttributes) != 1 ||
		aws.ToString(in.UserAttributes[0].Name) != "custom:sesion_id" || aws.ToString(in.UserAttributes[0].Value) != "ses-ai27" {
		t.Errorf("AdminUpdateUserAttributes mal armado: %+v", in)
	}
	if err := adaptadorDePrueba(f).LinkSesion(context.Background(), "no-es-de-cognito", "ses"); !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("id inválido: esperaba ErrProveedorNoDisponible, obtuvo %v", err)
	}
}

func TestConfigValidateNombraLosCamposSinValores(t *testing.T) {
	err := Config{Region: "us-east-1"}.Validate()
	if err == nil {
		t.Fatal("esperaba error")
	}
	for _, campo := range []string{"UserPoolID", "ClientID", "Timeout"} {
		if !strings.Contains(err.Error(), campo) {
			t.Errorf("el error no nombra %s: %q", campo, err)
		}
	}
	if err := (Config{UserPoolID: "p", ClientID: "c", Timeout: time.Second}).Validate(); err != nil {
		t.Errorf("config completa: %v", err)
	}
}
