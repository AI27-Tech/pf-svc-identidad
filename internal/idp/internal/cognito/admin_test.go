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
		quiereErr bool
	}{
		"mismo tenant y rol: devuelve el sub sin tocar grupos": {
			attrs("sub", subDePrueba, "custom:tenant_id", tenantDePrueba), []types.GroupType{grupo("monitorista")},
			[]string{"AdminCreateUser", "AdminGetUser", "AdminListGroupsForUser"}, false,
		},
		"sin grupo (falló una corrida anterior): completa el grupo": {
			attrs("sub", subDePrueba, "custom:tenant_id", tenantDePrueba), nil,
			[]string{"AdminCreateUser", "AdminGetUser", "AdminListGroupsForUser", "AdminAddUserToGroup:monitorista"}, false,
		},
		"otro tenant: no reutiliza": {
			attrs("sub", subDePrueba, "custom:tenant_id", "tenant-b"), []types.GroupType{grupo("monitorista")},
			[]string{"AdminCreateUser", "AdminGetUser"}, true,
		},
		"otro rol: no lo deja en dos grupos": {
			attrs("sub", subDePrueba, "custom:tenant_id", tenantDePrueba), []types.GroupType{grupo("administrador")},
			[]string{"AdminCreateUser", "AdminGetUser", "AdminListGroupsForUser"}, true,
		},
	}
	for nombre, c := range casos {
		t.Run(nombre, func(t *testing.T) {
			f := &adminFalso{errs: map[string]error{"AdminCreateUser": existe}, atributos: c.atributos, grupos: c.grupos}
			sub, err := adminDePrueba(f).CrearUsuario(context.Background(), nuevoDePrueba)
			if c.quiereErr {
				if !errors.Is(err, idp.ErrProveedorNoDisponible) || sub != "" {
					t.Errorf("esperaba ErrProveedorNoDisponible sin sub, obtuvo %q, %v", sub, err)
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

func TestResolucionSubSinUsuarioOSubInvalido(t *testing.T) {
	// Sin usuario con ese sub: error reintentable y no se toca nada.
	f := &adminFalso{}
	if err := adminDePrueba(f).DeshabilitarUsuario(context.Background(), subDePrueba); !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("sub sin usuario: esperaba ErrProveedorNoDisponible, obtuvo %v", err)
	}
	if want := []string{llamadaListUsers}; !reflect.DeepEqual(f.llamadas, want) {
		t.Errorf("llamadas = %v, se esperaba %v", f.llamadas, want)
	}
	// Un sub que no es UUID no llega al filtro (no puede inyectar comillas).
	f = conUsuario()
	if err := adminDePrueba(f).HabilitarUsuario(context.Background(), `x" or sub = "y`); !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("sub inválido: esperaba ErrProveedorNoDisponible, obtuvo %v", err)
	}
	if len(f.llamadas) != 0 {
		t.Errorf("sub inválido: no debía llamar a Cognito, llamó %v", f.llamadas)
	}
}

// TestAdminClasificaTodoErrorComoReintentable: en IdpAdmin todo error de
// Cognito es ErrProveedorNoDisponible, igual que en Keycloak (el gobierno
// reintenta), y ninguno se confunde con un centinela de credencial o refresh.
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
