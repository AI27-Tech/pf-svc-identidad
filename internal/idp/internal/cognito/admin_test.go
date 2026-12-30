package cognito

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	cip "github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

const (
	subDePrueba      = "04181458-5051-7010-920b-e3a7c5e8a66a"
	usuarioDePrueba  = "ana@ai27.test"
	tenantDePrueba   = "tenant-a"
	filtroSubPrueba  = `sub = "` + subDePrueba + `"`
	llamadaListUsers = "ListUsers"
)

// adminFalso es un cliente de Cognito en memoria para IdpAdmin: anota cada
// llamada en orden con su entrada, y devuelve el error configurado por operación.
type adminFalso struct {
	api // operaciones no previstas: pánico

	llamadas []string
	entradas map[string][]any
	errs     map[string]error

	usuarios  []types.UserType      // respuesta de ListUsers
	atributos []types.AttributeType // respuesta de AdminGetUser
	grupos    []types.GroupType     // respuesta de AdminListGroupsForUser
	mfa       []string              // UserMFASettingList de AdminGetUser

	// Alta asistida: reto que sigue a NEW_PASSWORD_REQUIRED (por omisión MFA_SETUP).
	retoTrasContrasena types.ChallengeNameType
}

func (f *adminFalso) anotar(op string, in any) error {
	f.llamadas = append(f.llamadas, op)
	if f.entradas == nil {
		f.entradas = map[string][]any{}
	}
	f.entradas[op] = append(f.entradas[op], in)
	return f.errs[op]
}

func (f *adminFalso) AdminCreateUser(_ context.Context, in *cip.AdminCreateUserInput, _ ...func(*cip.Options)) (*cip.AdminCreateUserOutput, error) {
	return &cip.AdminCreateUserOutput{User: &types.UserType{Attributes: []types.AttributeType{{Name: aws.String("sub"), Value: aws.String(subDePrueba)}}}}, f.anotar("AdminCreateUser", in)
}

func (f *adminFalso) AdminGetUser(_ context.Context, in *cip.AdminGetUserInput, _ ...func(*cip.Options)) (*cip.AdminGetUserOutput, error) {
	return &cip.AdminGetUserOutput{UserAttributes: f.atributos, Enabled: true, UserMFASettingList: f.mfa}, f.anotar("AdminGetUser", in)
}

func (f *adminFalso) AdminListGroupsForUser(_ context.Context, in *cip.AdminListGroupsForUserInput, _ ...func(*cip.Options)) (*cip.AdminListGroupsForUserOutput, error) {
	return &cip.AdminListGroupsForUserOutput{Groups: f.grupos}, f.anotar("AdminListGroupsForUser", in)
}

func (f *adminFalso) AdminAddUserToGroup(_ context.Context, in *cip.AdminAddUserToGroupInput, _ ...func(*cip.Options)) (*cip.AdminAddUserToGroupOutput, error) {
	return &cip.AdminAddUserToGroupOutput{}, f.anotar("AdminAddUserToGroup:"+aws.ToString(in.GroupName), in)
}

func (f *adminFalso) AdminRemoveUserFromGroup(_ context.Context, in *cip.AdminRemoveUserFromGroupInput, _ ...func(*cip.Options)) (*cip.AdminRemoveUserFromGroupOutput, error) {
	return &cip.AdminRemoveUserFromGroupOutput{}, f.anotar("AdminRemoveUserFromGroup:"+aws.ToString(in.GroupName), in)
}

func (f *adminFalso) AdminDisableUser(_ context.Context, in *cip.AdminDisableUserInput, _ ...func(*cip.Options)) (*cip.AdminDisableUserOutput, error) {
	return &cip.AdminDisableUserOutput{}, f.anotar("AdminDisableUser", in)
}

func (f *adminFalso) AdminEnableUser(_ context.Context, in *cip.AdminEnableUserInput, _ ...func(*cip.Options)) (*cip.AdminEnableUserOutput, error) {
	return &cip.AdminEnableUserOutput{}, f.anotar("AdminEnableUser", in)
}

func (f *adminFalso) AdminUpdateUserAttributes(_ context.Context, in *cip.AdminUpdateUserAttributesInput, _ ...func(*cip.Options)) (*cip.AdminUpdateUserAttributesOutput, error) {
	return &cip.AdminUpdateUserAttributesOutput{}, f.anotar("AdminUpdateUserAttributes", in)
}

func (f *adminFalso) ListUsers(_ context.Context, in *cip.ListUsersInput, _ ...func(*cip.Options)) (*cip.ListUsersOutput, error) {
	return &cip.ListUsersOutput{Users: f.usuarios}, f.anotar(llamadaListUsers, in)
}

func (f *adminFalso) AdminSetUserPassword(_ context.Context, in *cip.AdminSetUserPasswordInput, _ ...func(*cip.Options)) (*cip.AdminSetUserPasswordOutput, error) {
	return &cip.AdminSetUserPasswordOutput{}, f.anotar("AdminSetUserPassword", in)
}

// Alta asistida. Cada paso devuelve una sesión propia para comprobar que el
// siguiente usa la del anterior.

const (
	usuarioCanonico = "ana-canonico" // USER_ID_FOR_SRP y `username` del access token
	secretoDePrueba = "JBSWY3DPEHPK3PXP"
)

func (f *adminFalso) AdminInitiateAuth(_ context.Context, in *cip.AdminInitiateAuthInput, _ ...func(*cip.Options)) (*cip.AdminInitiateAuthOutput, error) {
	return &cip.AdminInitiateAuthOutput{
		ChallengeName: types.ChallengeNameTypeNewPasswordRequired, Session: aws.String("s-inicio"),
		ChallengeParameters: map[string]string{"USER_ID_FOR_SRP": usuarioCanonico},
	}, f.anotar("AdminInitiateAuth", in)
}

func (f *adminFalso) AdminRespondToAuthChallenge(_ context.Context, in *cip.AdminRespondToAuthChallengeInput, _ ...func(*cip.Options)) (*cip.AdminRespondToAuthChallengeOutput, error) {
	err := f.anotar("AdminRespondToAuthChallenge:"+string(in.ChallengeName), in)
	if in.ChallengeName == types.ChallengeNameTypeMfaSetup {
		access := jwtDePrueba(`{"sid":"` + sidDePrueba + `","username":"` + usuarioCanonico + `"}`)
		return &cip.AdminRespondToAuthChallengeOutput{AuthenticationResult: &types.AuthenticationResultType{AccessToken: aws.String(access), ExpiresIn: 3600}}, err
	}
	reto := f.retoTrasContrasena
	if reto == "" {
		reto = types.ChallengeNameTypeMfaSetup
	}
	return &cip.AdminRespondToAuthChallengeOutput{ChallengeName: reto, Session: aws.String("s-contrasena")}, err
}

func (f *adminFalso) AssociateSoftwareToken(_ context.Context, in *cip.AssociateSoftwareTokenInput, _ ...func(*cip.Options)) (*cip.AssociateSoftwareTokenOutput, error) {
	return &cip.AssociateSoftwareTokenOutput{SecretCode: aws.String(secretoDePrueba), Session: aws.String("s-asociar")}, f.anotar("AssociateSoftwareToken", in)
}

func (f *adminFalso) VerifySoftwareToken(_ context.Context, in *cip.VerifySoftwareTokenInput, _ ...func(*cip.Options)) (*cip.VerifySoftwareTokenOutput, error) {
	return &cip.VerifySoftwareTokenOutput{Status: types.VerifySoftwareTokenResponseTypeSuccess, Session: aws.String("s-verificar")}, f.anotar("VerifySoftwareToken", in)
}

func (f *adminFalso) AdminSetUserMFAPreference(_ context.Context, in *cip.AdminSetUserMFAPreferenceInput, _ ...func(*cip.Options)) (*cip.AdminSetUserMFAPreferenceOutput, error) {
	return &cip.AdminSetUserMFAPreferenceOutput{}, f.anotar("AdminSetUserMFAPreference", in)
}

func (f *adminFalso) AdminRevokeUserSession(_ context.Context, in *cip.AdminRevokeUserSessionInput, _ ...func(*cip.Options)) (*cip.AdminRevokeUserSessionOutput, error) {
	return &cip.AdminRevokeUserSessionOutput{}, f.anotar("AdminRevokeUserSession", in)
}

// interaccionFalsa es la persona presente: da la contraseña y el código, y
// guarda lo que se le mostró.
type interaccionFalsa struct{ secreto, uri string }

func (*interaccionFalsa) ContrasenaNueva() (string, error) { return "Nueva-Contrasena-1!", nil }
func (i *interaccionFalsa) MostrarTOTP(secreto, uri string) error {
	i.secreto, i.uri = secreto, uri
	return nil
}
func (*interaccionFalsa) CodigoTOTP() (string, error) { return "123456", nil }

// conUsuario es un falso cuyo ListUsers encuentra al usuario de prueba.
func conUsuario() *adminFalso {
	return &adminFalso{usuarios: []types.UserType{{Username: aws.String(usuarioDePrueba)}}}
}

func grupo(nombre string) types.GroupType { return types.GroupType{GroupName: aws.String(nombre)} }

func attrs(kv ...string) []types.AttributeType {
	var out []types.AttributeType
	for i := 0; i < len(kv); i += 2 {
		out = append(out, types.AttributeType{Name: aws.String(kv[i]), Value: aws.String(kv[i+1])})
	}
	return out
}

func adminDePrueba(f *adminFalso) *adapter {
	return newAdapter(Config{UserPoolID: "us-east-1_pool", ClientID: "cliente", Timeout: time.Second}, f)
}

var nuevoDePrueba = idp.NuevoUsuario{Usuario: usuarioDePrueba, Nombre: "Ana", TenantID: tenantDePrueba, Rol: "monitorista"}

func TestCrearUsuarioArmaLaAltaYAgregaAlGrupo(t *testing.T) {
	f := &adminFalso{}
	sub, err := adminDePrueba(f).CrearUsuario(context.Background(), nuevoDePrueba)
	if err != nil || sub != subDePrueba {
		t.Fatalf("CrearUsuario = %q, %v; se esperaba %q", sub, err, subDePrueba)
	}
	if want := []string{"AdminCreateUser", "AdminAddUserToGroup:monitorista"}; !reflect.DeepEqual(f.llamadas, want) {
		t.Errorf("llamadas = %v, se esperaba %v", f.llamadas, want)
	}
	in := f.entradas["AdminCreateUser"][0].(*cip.AdminCreateUserInput)
	if aws.ToString(in.Username) != usuarioDePrueba || in.MessageAction != types.MessageActionTypeSuppress {
		t.Errorf("AdminCreateUser mal armado: %+v", in)
	}
	if !reflect.DeepEqual(in.UserAttributes, attrs("custom:tenant_id", tenantDePrueba, "name", "Ana")) {
		t.Errorf("atributos = %v; se esperaban solo custom:tenant_id y name", in.UserAttributes)
	}
	if !cumplePolitica(aws.ToString(in.TemporaryPassword)) {
		t.Error("la contraseña temporal no cumple la política por omisión de Cognito")
	}
}

func TestCrearUsuarioIdempotente(t *testing.T) {
	existe := &types.UsernameExistsException{Message: aws.String("User account already exists")}
	casos := map[string]struct {
		atributos []types.AttributeType
		grupos    []types.GroupType
		llamadas  []string
		quiereErr error // nil = alta idempotente exitosa
	}{
		"mismo tenant y rol: devuelve el sub sin tocar grupos": {
			attrs("sub", subDePrueba, "custom:tenant_id", tenantDePrueba), []types.GroupType{grupo("monitorista")},
			[]string{"AdminCreateUser", "AdminGetUser", "AdminListGroupsForUser"}, nil,
		},
		"sin grupo (falló una corrida anterior): completa el grupo": {
			attrs("sub", subDePrueba, "custom:tenant_id", tenantDePrueba), nil,
			[]string{"AdminCreateUser", "AdminGetUser", "AdminListGroupsForUser", "AdminAddUserToGroup:monitorista"}, nil,
		},
		// Conflicto: permanente, no reintentable (DEC-192 #1).
		"otro tenant: no reutiliza": {
			attrs("sub", subDePrueba, "custom:tenant_id", "tenant-b"), []types.GroupType{grupo("monitorista")},
			[]string{"AdminCreateUser", "AdminGetUser"}, idp.ErrConflicto,
		},
		"otro rol: no lo deja en dos grupos": {
			attrs("sub", subDePrueba, "custom:tenant_id", tenantDePrueba), []types.GroupType{grupo("administrador")},
			[]string{"AdminCreateUser", "AdminGetUser", "AdminListGroupsForUser"}, idp.ErrConflicto,
		},
	}
	for nombre, c := range casos {
		t.Run(nombre, func(t *testing.T) {
			f := &adminFalso{errs: map[string]error{"AdminCreateUser": existe}, atributos: c.atributos, grupos: c.grupos}
			sub, err := adminDePrueba(f).CrearUsuario(context.Background(), nuevoDePrueba)
			if c.quiereErr != nil {
				if !errors.Is(err, c.quiereErr) || sub != "" {
					t.Errorf("esperaba %v sin sub, obtuvo %q, %v", c.quiereErr, sub, err)
				}
				// Un conflicto NO debe verse como caída del proveedor: el
				// gobierno lo reintentaría tres veces sin converger.
				if errors.Is(err, idp.ErrProveedorNoDisponible) {
					t.Errorf("el conflicto no debe ser ErrProveedorNoDisponible: %v", err)
				}
			} else if err != nil || sub != subDePrueba {
				t.Errorf("CrearUsuario = %q, %v; se esperaba %q", sub, err, subDePrueba)
			}
			if !reflect.DeepEqual(f.llamadas, c.llamadas) {
				t.Errorf("llamadas = %v, se esperaba %v", f.llamadas, c.llamadas)
			}
		})
	}
}

func TestMoverDeGrupoQuitaAntesDeAgregar(t *testing.T) {
	f := conUsuario()
	if err := adminDePrueba(f).MoverDeGrupo(context.Background(), subDePrueba, "monitorista", "supervisor"); err != nil {
		t.Fatalf("MoverDeGrupo: %v", err)
	}
	want := []string{llamadaListUsers, "AdminRemoveUserFromGroup:monitorista", "AdminAddUserToGroup:supervisor"}
	if !reflect.DeepEqual(f.llamadas, want) {
		t.Errorf("llamadas = %v, se esperaba %v", f.llamadas, want)
	}
	if u := aws.ToString(f.entradas["AdminAddUserToGroup:supervisor"][0].(*cip.AdminAddUserToGroupInput).Username); u != usuarioDePrueba {
		t.Errorf("Username = %q; se esperaba el resuelto por sub (%q)", u, usuarioDePrueba)
	}
}

func TestMoverDeGrupoFallaAlAgregarDejaSinRolYEsReintentable(t *testing.T) {
	f := conUsuario()
	f.errs = map[string]error{"AdminAddUserToGroup:supervisor": errAPI("TooManyRequestsException")}
	err := adminDePrueba(f).MoverDeGrupo(context.Background(), subDePrueba, "monitorista", "supervisor")
	if !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Fatalf("esperaba ErrProveedorNoDisponible (reintentable), obtuvo %v", err)
	}
	// Sin compensación: no se vuelve a agregar el grupo anterior.
	want := []string{llamadaListUsers, "AdminRemoveUserFromGroup:monitorista", "AdminAddUserToGroup:supervisor"}
	if !reflect.DeepEqual(f.llamadas, want) {
		t.Errorf("llamadas = %v, se esperaba %v", f.llamadas, want)
	}
}

func TestMoverDeGrupoFallaAlQuitarNoAgrega(t *testing.T) {
	f := conUsuario()
	f.errs = map[string]error{"AdminRemoveUserFromGroup:monitorista": errAPI("InternalErrorException")}
	if err := adminDePrueba(f).MoverDeGrupo(context.Background(), subDePrueba, "monitorista", "supervisor"); !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Fatalf("esperaba ErrProveedorNoDisponible, obtuvo %v", err)
	}
	if want := []string{llamadaListUsers, "AdminRemoveUserFromGroup:monitorista"}; !reflect.DeepEqual(f.llamadas, want) {
		t.Errorf("llamadas = %v, se esperaba %v: no debía agregar con el grupo anterior puesto", f.llamadas, want)
	}
}

func TestMoverDeGrupoSinAnteriorSoloAgrega(t *testing.T) {
	f := conUsuario()
	if err := adminDePrueba(f).MoverDeGrupo(context.Background(), subDePrueba, "", "cliente"); err != nil {
		t.Fatalf("MoverDeGrupo: %v", err)
	}
	if want := []string{llamadaListUsers, "AdminAddUserToGroup:cliente"}; !reflect.DeepEqual(f.llamadas, want) {
		t.Errorf("llamadas = %v, se esperaba %v", f.llamadas, want)
	}
}

// TestResolucionSubAUsername: cada operación sobre un usuario existente resuelve
// el Username con ListUsers y el filtro por sub, porque Cognito no acepta el sub
// como Username (medido en E4-T11).
func TestResolucionSubAUsername(t *testing.T) {
	ops := map[string]struct {
		llamar  func(a *adapter) error
		llamada string
	}{
		"DeshabilitarUsuario": {func(a *adapter) error { return a.DeshabilitarUsuario(context.Background(), subDePrueba) }, "AdminDisableUser"},
		"HabilitarUsuario":    {func(a *adapter) error { return a.HabilitarUsuario(context.Background(), subDePrueba) }, "AdminEnableUser"},
		"ActualizarNombre":    {func(a *adapter) error { return a.ActualizarNombre(context.Background(), subDePrueba, "Ana B") }, "AdminUpdateUserAttributes"},
	}
	for nombre, op := range ops {
		t.Run(nombre, func(t *testing.T) {
			f := conUsuario()
			if err := op.llamar(adminDePrueba(f)); err != nil {
				t.Fatalf("%s: %v", nombre, err)
			}
			if want := []string{llamadaListUsers, op.llamada}; !reflect.DeepEqual(f.llamadas, want) {
				t.Errorf("llamadas = %v, se esperaba %v", f.llamadas, want)
			}
			lu := f.entradas[llamadaListUsers][0].(*cip.ListUsersInput)
			if aws.ToString(lu.Filter) != filtroSubPrueba || aws.ToInt32(lu.Limit) != 1 {
				t.Errorf("ListUsers mal armado: filtro %q, límite %d", aws.ToString(lu.Filter), aws.ToInt32(lu.Limit))
			}
		})
	}

	// ActualizarNombre manda solo `name`.
	f := conUsuario()
	_ = adminDePrueba(f).ActualizarNombre(context.Background(), subDePrueba, "Ana B")
	in := f.entradas["AdminUpdateUserAttributes"][0].(*cip.AdminUpdateUserAttributesInput)
	if aws.ToString(in.Username) != usuarioDePrueba || !reflect.DeepEqual(in.UserAttributes, attrs("name", "Ana B")) {
		t.Errorf("AdminUpdateUserAttributes mal armado: %q %v", aws.ToString(in.Username), in.UserAttributes)
	}
}

// TestResolucionSubSinUsuarioOSubInvalido: un `sub` que no está en el pool es
// ErrUsuarioNoEncontrado en CUALQUIER operación, no una caída del proveedor
// (DEC-192 #1): es permanente y el panel ve 404 en vez de un reintento que no
// converge.
func TestResolucionSubSinUsuarioOSubInvalido(t *testing.T) {
	ops := map[string]func(a *adapter, sub string) error{
		"DeshabilitarUsuario": func(a *adapter, sub string) error { return a.DeshabilitarUsuario(context.Background(), sub) },
		"HabilitarUsuario":    func(a *adapter, sub string) error { return a.HabilitarUsuario(context.Background(), sub) },
		"ActualizarNombre":    func(a *adapter, sub string) error { return a.ActualizarNombre(context.Background(), sub, "Ana B") },
		"MoverDeGrupo": func(a *adapter, sub string) error {
			return a.MoverDeGrupo(context.Background(), sub, "monitorista", "supervisor")
		},
	}
	for nombre, llamar := range ops {
		t.Run(nombre+": sub que no está en el pool", func(t *testing.T) {
			f := &adminFalso{} // ListUsers no devuelve a nadie
			err := llamar(adminDePrueba(f), subDePrueba)
			if !errors.Is(err, idp.ErrUsuarioNoEncontrado) {
				t.Errorf("esperaba ErrUsuarioNoEncontrado, obtuvo %v", err)
			}
			if errors.Is(err, idp.ErrProveedorNoDisponible) {
				t.Errorf("no debe ser ErrProveedorNoDisponible (el gobierno lo reintentaría): %v", err)
			}
			// No toca nada más: solo la búsqueda.
			if want := []string{llamadaListUsers}; !reflect.DeepEqual(f.llamadas, want) {
				t.Errorf("llamadas = %v, se esperaba %v", f.llamadas, want)
			}
		})
		t.Run(nombre+": sub que no es UUID", func(t *testing.T) {
			// No llega al filtro (no puede inyectar comillas) y tampoco está en
			// el pool: mismo centinela, sin tocar Cognito.
			f := conUsuario()
			if err := llamar(adminDePrueba(f), `x" or sub = "y`); !errors.Is(err, idp.ErrUsuarioNoEncontrado) {
				t.Errorf("sub inválido: esperaba ErrUsuarioNoEncontrado, obtuvo %v", err)
			}
			if len(f.llamadas) != 0 {
				t.Errorf("sub inválido: no debía llamar a Cognito, llamó %v", f.llamadas)
			}
		})
	}
}

// TestAdminClasificaTodoErrorComoReintentable: en IdpAdmin todo error de la API
// de Cognito es ErrProveedorNoDisponible, igual que en Keycloak (el gobierno
// reintenta), y ninguno se confunde con un centinela de credencial o refresh.
// Las dos causas permanentes (conflicto y `sub` inexistente) las decide el
// adaptador, no la tabla de códigos, y se cubren arriba.
func TestAdminClasificaTodoErrorComoReintentable(t *testing.T) {
	ctx := context.Background()
	for _, op := range []string{opCrearUsuario, opDeshabilitarUsuario, opHabilitarUsuario, opMoverDeGrupo, opActualizarNombre} {
		for _, codigo := range []string{"NotAuthorizedException", "UserNotFoundException", "ResourceNotFoundException", "TooManyRequestsException", "InvalidParameterException", "AccessDeniedException"} {
			cat, _ := classify(op, ctx, ctx, errAPI(codigo))
			if err := errorDe(op, cat, nil); !errors.Is(err, idp.ErrProveedorNoDisponible) {
				t.Errorf("%s %s: esperaba ErrProveedorNoDisponible, obtuvo %v", op, codigo, err)
			}
		}
	}
	// Un error de Cognito en CrearUsuario distinto de "ya existe" no se trata como alta repetida.
	f := &adminFalso{errs: map[string]error{"AdminCreateUser": errAPI("InvalidParameterException")}}
	if _, err := adminDePrueba(f).CrearUsuario(ctx, nuevoDePrueba); !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("esperaba ErrProveedorNoDisponible, obtuvo %v", err)
	}
	if want := []string{"AdminCreateUser"}; !reflect.DeepEqual(f.llamadas, want) {
		t.Errorf("llamadas = %v, se esperaba %v", f.llamadas, want)
	}
}

// cumplePolitica es la política por omisión de Cognito.
func cumplePolitica(p string) bool {
	var may, min, num, sim bool
	for _, r := range p {
		switch {
		case unicode.IsUpper(r):
			may = true
		case unicode.IsLower(r):
			min = true
		case unicode.IsDigit(r):
			num = true
		case strings.ContainsRune(`^$*.[]{}()?"!@#%&/\,><':;|_~=+-`+"`", r):
			sim = true
		}
	}
	return len(p) >= 8 && may && min && num && sim
}

func TestContrasenaTemporalCumpleLaPoliticaYNoSeRepite(t *testing.T) {
	vistas := map[string]bool{}
	for range 200 {
		p := contrasenaTemporal()
		if !cumplePolitica(p) {
			t.Fatalf("no cumple la política: largo %d", len(p))
		}
		if vistas[p] {
			t.Fatal("contraseña repetida")
		}
		vistas[p] = true
	}
}

func TestURITOTP(t *testing.T) {
	got := uriTOTP("ana@ai27.test", "JBSWY3DPEHPK3PXP")
	want := "otpauth://totp/Argos:ana@ai27.test?issuer=Argos&secret=JBSWY3DPEHPK3PXP"
	if got != want {
		t.Errorf("uriTOTP = %q, se esperaba %q", got, want)
	}
}

func TestAltaAsistidaRechazaAUsuarioConTOTP(t *testing.T) {
	f := &adminFalso{mfa: []string{"SOFTWARE_TOKEN_MFA"}}
	err := adminDePrueba(f).AltaAsistida(context.Background(), usuarioDePrueba, nil)
	if !errors.Is(err, ErrYaTieneTOTP) {
		t.Fatalf("esperaba ErrYaTieneTOTP, obtuvo %v", err)
	}
	if want := []string{"AdminGetUser"}; !reflect.DeepEqual(f.llamadas, want) {
		t.Errorf("llamadas = %v, se esperaba %v: no debía cambiar la contraseña", f.llamadas, want)
	}
}

func TestAltaAsistidaFlujoCompleto(t *testing.T) {
	f := &adminFalso{}
	in := &interaccionFalsa{}
	if err := adminDePrueba(f).AltaAsistida(context.Background(), usuarioDePrueba, in); err != nil {
		t.Fatalf("AltaAsistida: %v", err)
	}
	want := []string{
		"AdminGetUser", "AdminSetUserPassword", "AdminInitiateAuth",
		"AdminRespondToAuthChallenge:NEW_PASSWORD_REQUIRED",
		"AssociateSoftwareToken", "VerifySoftwareToken",
		"AdminSetUserMFAPreference", // la marca va antes del cierre del reto
		"AdminRespondToAuthChallenge:MFA_SETUP", "AdminRevokeUserSession",
	}
	if !reflect.DeepEqual(f.llamadas, want) {
		t.Fatalf("llamadas = %v\nse esperaba    %v", f.llamadas, want)
	}

	// La temporal que se fija es la que se usa para iniciar sesión.
	temp := aws.ToString(f.entradas["AdminSetUserPassword"][0].(*cip.AdminSetUserPasswordInput).Password)
	ini := f.entradas["AdminInitiateAuth"][0].(*cip.AdminInitiateAuthInput)
	if temp == "" || ini.AuthParameters["PASSWORD"] != temp || ini.AuthFlow != types.AuthFlowTypeAdminUserPasswordAuth {
		t.Errorf("AdminInitiateAuth no usa la temporal recién fijada: %+v", ini)
	}

	// Cada paso usa la sesión del anterior.
	contrasena := f.entradas["AdminRespondToAuthChallenge:NEW_PASSWORD_REQUIRED"][0].(*cip.AdminRespondToAuthChallengeInput)
	asociar := f.entradas["AssociateSoftwareToken"][0].(*cip.AssociateSoftwareTokenInput)
	verificar := f.entradas["VerifySoftwareToken"][0].(*cip.VerifySoftwareTokenInput)
	cierre := f.entradas["AdminRespondToAuthChallenge:MFA_SETUP"][0].(*cip.AdminRespondToAuthChallengeInput)
	if aws.ToString(contrasena.Session) != "s-inicio" || aws.ToString(asociar.Session) != "s-contrasena" ||
		aws.ToString(verificar.Session) != "s-asociar" || aws.ToString(cierre.Session) != "s-verificar" {
		t.Errorf("sesiones encadenadas mal: %q %q %q %q", aws.ToString(contrasena.Session),
			aws.ToString(asociar.Session), aws.ToString(verificar.Session), aws.ToString(cierre.Session))
	}
	if contrasena.ChallengeResponses["NEW_PASSWORD"] != "Nueva-Contrasena-1!" || contrasena.ChallengeResponses["USERNAME"] != usuarioCanonico {
		t.Errorf("NEW_PASSWORD_REQUIRED mal armado: %v", contrasena.ChallengeResponses)
	}
	if aws.ToString(verificar.UserCode) != "123456" {
		t.Errorf("VerifySoftwareToken con código %q", aws.ToString(verificar.UserCode))
	}
	if in.secreto != secretoDePrueba || in.uri != uriTOTP(usuarioCanonico, secretoDePrueba) {
		t.Errorf("MostrarTOTP(%q, %q)", in.secreto, in.uri)
	}

	// El trigger exige un sesion_id para emitir.
	if cierre.ClientMetadata["sesion_id"] == "" {
		t.Errorf("la respuesta a MFA_SETUP no lleva ClientMetadata[sesion_id]: %v", cierre.ClientMetadata)
	}

	// TOTP marcado como preferido, con el username canónico.
	pref := f.entradas["AdminSetUserMFAPreference"][0].(*cip.AdminSetUserMFAPreferenceInput)
	if aws.ToString(pref.Username) != usuarioCanonico || pref.SoftwareTokenMfaSettings == nil ||
		!pref.SoftwareTokenMfaSettings.Enabled || !pref.SoftwareTokenMfaSettings.PreferredMfa {
		t.Errorf("AdminSetUserMFAPreference mal armado: %q %+v", aws.ToString(pref.Username), pref.SoftwareTokenMfaSettings)
	}

	// Se revoca la sesión del token: su username y su sid.
	rev := f.entradas["AdminRevokeUserSession"][0].(*cip.AdminRevokeUserSessionInput)
	if aws.ToString(rev.Username) != usuarioCanonico || aws.ToString(rev.SessionId) != sidDePrueba {
		t.Errorf("AdminRevokeUserSession(%q, %q); se esperaba (%q, %q)", aws.ToString(rev.Username), aws.ToString(rev.SessionId), usuarioCanonico, sidDePrueba)
	}
}

// TestAltaAsistidaReparaLaMarca: si AdminSetUserMFAPreference falla después
// de verificar el TOTP, la corrida siguiente (que no ve la marca) recibe
// SOFTWARE_TOKEN_MFA y escribe la marca. Con la marca, la tercera se detiene
// sin cambiar la contraseña (TestAltaAsistidaRechazaAUsuarioConTOTP).
func TestAltaAsistidaReparaLaMarca(t *testing.T) {
	ctx := context.Background()
	f := &adminFalso{errs: map[string]error{"AdminSetUserMFAPreference": errAPI("InternalErrorException")}}
	if err := adminDePrueba(f).AltaAsistida(ctx, usuarioDePrueba, &interaccionFalsa{}); err == nil {
		t.Fatal("corrida 1: esperaba error al fallar la marca")
	}
	if ultima := f.llamadas[len(f.llamadas)-1]; ultima != "AdminSetUserMFAPreference" {
		t.Fatalf("corrida 1: llamadas = %v; debía detenerse en la marca, sin cerrar el reto", f.llamadas)
	}

	// Corrida 2: el TOTP ya está verificado pero sin marca.
	f = &adminFalso{retoTrasContrasena: types.ChallengeNameTypeSoftwareTokenMfa}
	err := adminDePrueba(f).AltaAsistida(ctx, usuarioDePrueba, &interaccionFalsa{})
	if err == nil || errors.Is(err, ErrYaTieneTOTP) {
		t.Fatalf("corrida 2: esperaba el aviso de TOTP previo, obtuvo %v", err)
	}
	want := []string{"AdminGetUser", "AdminSetUserPassword", "AdminInitiateAuth", "AdminRespondToAuthChallenge:NEW_PASSWORD_REQUIRED", "AdminSetUserMFAPreference"}
	if !reflect.DeepEqual(f.llamadas, want) {
		t.Fatalf("corrida 2: llamadas = %v\nse esperaba    %v", f.llamadas, want)
	}
	pref := f.entradas["AdminSetUserMFAPreference"][0].(*cip.AdminSetUserMFAPreferenceInput)
	if aws.ToString(pref.Username) != usuarioCanonico || !pref.SoftwareTokenMfaSettings.Enabled || !pref.SoftwareTokenMfaSettings.PreferredMfa {
		t.Errorf("corrida 2: marca mal armada: %q %+v", aws.ToString(pref.Username), pref.SoftwareTokenMfaSettings)
	}
}
