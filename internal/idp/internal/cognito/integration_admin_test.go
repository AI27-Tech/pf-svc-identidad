//go:build integration

package cognito

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	cip "github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/google/uuid"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp/idptest"
)

// La administración (E4-T11) y el alta asistida (DEC-188 #3) se prueban contra
// un pool real con solo IDENTIDAD_COGNITO_IT_USER_POOL_ID, _CLIENT_ID y _REGION.
// El pool necesita los grupos de rol `administrador`, `jefe_operativo`,
// `monitorista` y `cliente` (los que usan estas pruebas y la suite idptest).
//
// Cada usuario que se crea lleva el prefijo `it-admin-` y se borra al final con
// AdminDeleteUser en un t.Cleanup. Nunca se tocan otros usuarios del pool.

const prefijoIT = "it-admin-"

func cargarPoolIT(t *testing.T) Config {
	t.Helper()
	var faltan []string
	v := func(nombre string) string {
		x := os.Getenv("IDENTIDAD_COGNITO_IT_" + nombre)
		if x == "" {
			faltan = append(faltan, "IDENTIDAD_COGNITO_IT_"+nombre)
		}
		return x
	}
	cfg := Config{UserPoolID: v("USER_POOL_ID"), ClientID: v("CLIENT_ID"), Region: v("REGION"), Timeout: 10 * time.Second}
	if len(faltan) > 0 {
		t.Skipf("sin user pool de Cognito para integración: faltan %s", strings.Join(faltan, ", "))
	}
	return cfg
}

// crudo es el cliente del SDK sin el adaptador, para leer el estado real y
// borrar los usuarios de prueba.
func crudo(t *testing.T, cfg Config) *cip.Client {
	t.Helper()
	awsCfg, err := cargarAWS(cfg)
	if err != nil {
		t.Fatalf("configuración de AWS: %v", err)
	}
	return cip.NewFromConfig(awsCfg)
}

// limpiar registra el borrado del usuario de prueba al final de t.
func limpiar(t *testing.T, cfg Config, c *cip.Client, usuario string) {
	t.Helper()
	if !strings.HasPrefix(usuario, prefijoIT) {
		t.Fatalf("usuario de prueba sin prefijo %s: %q", prefijoIT, usuario)
	}
	t.Cleanup(func() {
		_, err := c.AdminDeleteUser(context.Background(), &cip.AdminDeleteUserInput{UserPoolId: aws.String(cfg.UserPoolID), Username: aws.String(usuario)})
		var nf interface{ ErrorCode() string }
		if err != nil && !(errors.As(err, &nf) && nf.ErrorCode() == "UserNotFoundException") {
			t.Errorf("no se pudo borrar %s: %v", usuario, err)
		}
	})
}

// conPrefijo envuelve la administración para que la suite de contrato, que usa
// nombres fijos, cree usuarios `it-admin-<corrida>-…` y los borre al final.
type conPrefijo struct {
	idp.IdpAdmin
	t       *testing.T
	cfg     Config
	c       *cip.Client
	corrida string
	mu      sync.Mutex
	vistos  map[string]bool
}

func (p *conPrefijo) CrearUsuario(ctx context.Context, u idp.NuevoUsuario) (string, error) {
	u.Usuario = prefijoIT + p.corrida + "-" + u.Usuario
	p.mu.Lock()
	if !p.vistos[u.Usuario] {
		p.vistos[u.Usuario] = true
		limpiar(p.t, p.cfg, p.c, u.Usuario)
	}
	p.mu.Unlock()
	return p.IdpAdmin.CrearUsuario(ctx, u)
}

func TestContratoAdminCognito(t *testing.T) {
	cfg := cargarPoolIT(t)
	c := crudo(t, cfg)
	corrida := uuid.NewString()[:8]
	idptest.EjecutarAdmin(t, func(t *testing.T) idp.IdpAdmin {
		a, err := New(cfg)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return &conPrefijo{IdpAdmin: a, t: t, cfg: cfg, c: c, corrida: corrida, vistos: map[string]bool{}}
	})
}

// gruposDe lee los grupos reales del usuario.
func gruposDe(t *testing.T, cfg Config, c *cip.Client, usuario string) []string {
	t.Helper()
	out, err := c.AdminListGroupsForUser(context.Background(), &cip.AdminListGroupsForUserInput{UserPoolId: aws.String(cfg.UserPoolID), Username: aws.String(usuario)})
	if err != nil {
		t.Fatalf("AdminListGroupsForUser: %v", err)
	}
	var g []string
	for _, x := range out.Groups {
		g = append(g, aws.ToString(x.GroupName))
	}
	return g
}

func usuarioReal(t *testing.T, cfg Config, c *cip.Client, usuario string) *cip.AdminGetUserOutput {
	t.Helper()
	out, err := c.AdminGetUser(context.Background(), &cip.AdminGetUserInput{UserPoolId: aws.String(cfg.UserPoolID), Username: aws.String(usuario)})
	if err != nil {
		t.Fatalf("AdminGetUser: %v", err)
	}
	return out
}

// TestAdminCognitoEstadoReal verifica contra el pool el estado que deja cada
// operación, no solo que no falle.
func TestAdminCognitoEstadoReal(t *testing.T) {
	cfg := cargarPoolIT(t)
	c := crudo(t, cfg)
	a, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	usuario := prefijoIT + uuid.NewString()[:8] + "@ai27.test"
	limpiar(t, cfg, c, usuario)
	nuevo := idp.NuevoUsuario{Usuario: usuario, Nombre: "Usuario IT", TenantID: "tenant-it-a", Rol: "monitorista"}

	sub, err := a.CrearUsuario(ctx, nuevo)
	if err != nil {
		t.Fatalf("CrearUsuario: %v", err)
	}
	u := usuarioReal(t, cfg, c, usuario)
	if got := atributo(u.UserAttributes, "sub"); got != sub {
		t.Errorf("sub devuelto %q, el del pool %q", sub, got)
	}
	if atributo(u.UserAttributes, "custom:tenant_id") != "tenant-it-a" || atributo(u.UserAttributes, "name") != "Usuario IT" {
		t.Errorf("atributos = %v", u.UserAttributes)
	}
	if u.UserStatus != "FORCE_CHANGE_PASSWORD" || !u.Enabled {
		t.Errorf("estado = %s, habilitado = %v; se esperaba FORCE_CHANGE_PASSWORD y habilitado", u.UserStatus, u.Enabled)
	}
	if g := gruposDe(t, cfg, c, usuario); !reflect.DeepEqual(g, []string{"monitorista"}) {
		t.Errorf("grupos = %v", g)
	}

	t.Run("sub no sirve como Username", func(t *testing.T) {
		_, err := c.AdminGetUser(ctx, &cip.AdminGetUserInput{UserPoolId: aws.String(cfg.UserPoolID), Username: aws.String(sub)})
		var e interface{ ErrorCode() string }
		if !errors.As(err, &e) || e.ErrorCode() != "UserNotFoundException" {
			t.Errorf("AdminGetUser con el sub como Username: se esperaba UserNotFoundException, obtuvo %v", err)
		}
	})

	t.Run("alta repetida tras fallar el grupo completa el grupo", func(t *testing.T) {
		if _, err := c.AdminRemoveUserFromGroup(ctx, &cip.AdminRemoveUserFromGroupInput{UserPoolId: aws.String(cfg.UserPoolID), Username: aws.String(usuario), GroupName: aws.String("monitorista")}); err != nil {
			t.Fatal(err)
		}
		if sub2, err := a.CrearUsuario(ctx, nuevo); err != nil || sub2 != sub {
			t.Fatalf("CrearUsuario repetido = %q, %v", sub2, err)
		}
		if g := gruposDe(t, cfg, c, usuario); !reflect.DeepEqual(g, []string{"monitorista"}) {
			t.Errorf("grupos = %v", g)
		}
	})

	t.Run("alta con otro tenant no reutiliza al usuario", func(t *testing.T) {
		otro := nuevo
		otro.TenantID = "tenant-it-b"
		if _, err := a.CrearUsuario(ctx, otro); !errors.Is(err, idp.ErrProveedorNoDisponible) {
			t.Errorf("esperaba ErrProveedorNoDisponible, obtuvo %v", err)
		}
	})

	t.Run("mover de grupo deja un solo grupo", func(t *testing.T) {
		if err := a.MoverDeGrupo(ctx, sub, "monitorista", "cliente"); err != nil {
			t.Fatalf("MoverDeGrupo: %v", err)
		}
		if g := gruposDe(t, cfg, c, usuario); !reflect.DeepEqual(g, []string{"cliente"}) {
			t.Errorf("grupos = %v; se esperaba solo cliente", g)
		}
		// Reintento tras quitar y antes de agregar: converge.
		if err := a.MoverDeGrupo(ctx, sub, "cliente", "monitorista"); err != nil {
			t.Fatal(err)
		}
		if err := a.MoverDeGrupo(ctx, sub, "cliente", "monitorista"); err != nil {
			t.Fatalf("MoverDeGrupo repetido: %v", err)
		}
		if g := gruposDe(t, cfg, c, usuario); !reflect.DeepEqual(g, []string{"monitorista"}) {
			t.Errorf("grupos = %v; se esperaba solo monitorista", g)
		}
	})

	t.Run("actualizar nombre no toca el tenant", func(t *testing.T) {
		if err := a.ActualizarNombre(ctx, sub, "Nombre Nuevo"); err != nil {
			t.Fatal(err)
		}
		u := usuarioReal(t, cfg, c, usuario)
		if atributo(u.UserAttributes, "name") != "Nombre Nuevo" || atributo(u.UserAttributes, "custom:tenant_id") != "tenant-it-a" || aws.ToString(u.Username) != usuario {
			t.Errorf("usuario = %s %v", aws.ToString(u.Username), u.UserAttributes)
		}
	})

	t.Run("deshabilitar y habilitar", func(t *testing.T) {
		for _, quiere := range []bool{false, false, true, true} {
			op := a.HabilitarUsuario
			if !quiere {
				op = a.DeshabilitarUsuario
			}
			if err := op(ctx, sub); err != nil {
				t.Fatal(err)
			}
			if got := usuarioReal(t, cfg, c, usuario).Enabled; got != quiere {
				t.Errorf("habilitado = %v, se esperaba %v", got, quiere)
			}
		}
	})

	t.Run("sub inexistente es reintentable", func(t *testing.T) {
		if err := a.DeshabilitarUsuario(ctx, uuid.NewString()); !errors.Is(err, idp.ErrProveedorNoDisponible) {
			t.Errorf("esperaba ErrProveedorNoDisponible, obtuvo %v", err)
		}
	})
}

// interaccionIT hace de la persona presente: escribe la contraseña, "escanea"
// el secreto y teclea el código que generaría su app.
type interaccionIT struct {
	t          *testing.T
	contrasena string
	secreto    string
	uri        string
	v          *ventanas
}

func (i *interaccionIT) ContrasenaNueva() (string, error) { return i.contrasena, nil }

func (i *interaccionIT) MostrarTOTP(secreto, uri string) error {
	i.secreto, i.uri = secreto, uri
	return nil
}

func (i *interaccionIT) CodigoTOTP() (string, error) {
	codigo, w := i.v.codigo(i.t, i.secreto)
	i.v.marcar(w)
	return codigo, nil
}

// TestAltaAsistidaCognito recorre la herramienta de punta a punta: alta con
// CrearUsuario, primer acceso con la contraseña y el TOTP, sesión revocada, y
// después un login normal con esa contraseña y ese TOTP. Cierra con el criterio
// de E4-T11: un usuario deshabilitado no puede iniciar sesión.
func TestAltaAsistidaCognito(t *testing.T) {
	cfg := cargarPoolIT(t)
	c := crudo(t, cfg)
	a, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	usuario := prefijoIT + uuid.NewString()[:8]
	limpiar(t, cfg, c, usuario)
	sub, err := a.CrearUsuario(ctx, idp.NuevoUsuario{Usuario: usuario, Nombre: "Alta IT", TenantID: "tenant-it", Rol: "monitorista"})
	if err != nil {
		t.Fatalf("CrearUsuario: %v", err)
	}

	in := &interaccionIT{t: t, contrasena: "Pw-" + contrasenaTemporal(), v: &ventanas{}}
	if err := a.AltaAsistida(ctx, usuario, in); err != nil {
		t.Fatalf("AltaAsistida: %v", err)
	}
	if in.secreto == "" || !strings.HasPrefix(in.uri, "otpauth://totp/Argos:"+usuario+"?") {
		t.Errorf("no se mostró el secreto o la URI: uri=%q", in.uri)
	}
	u := usuarioReal(t, cfg, c, usuario)
	if u.UserStatus != "CONFIRMED" || !reflect.DeepEqual(u.UserMFASettingList, []string{"SOFTWARE_TOKEN_MFA"}) {
		t.Errorf("estado = %s, MFA = %v; se esperaba CONFIRMED con SOFTWARE_TOKEN_MFA", u.UserStatus, u.UserMFASettingList)
	}
	ses, err := c.AdminListUserSessions(ctx, &cip.AdminListUserSessionsInput{UserPoolId: aws.String(cfg.UserPoolID), Username: aws.String(usuario)})
	if err != nil {
		t.Fatalf("AdminListUserSessions: %v", err)
	}
	if len(ses.Sessions) != 0 {
		t.Errorf("la herramienta dejó %d sesión(es) viva(s)", len(ses.Sessions))
	}

	// Segunda corrida: ya tiene TOTP, no cambia nada.
	if err := a.AltaAsistida(ctx, usuario, in); !errors.Is(err, ErrYaTieneTOTP) {
		t.Errorf("segunda corrida: esperaba ErrYaTieneTOTP, obtuvo %v", err)
	}

	// Login normal con lo que el usuario dio de alta.
	prov := conTOTP{IdentityProvider: a, t: t, secreto: in.secreto, v: in.v}
	cred := idp.Credentials{Usuario: usuario, Contrasena: in.contrasena, SegundoFactor: marcadorTOTP}
	tok, err := prov.Issue(ctx, cred, uuid.NewString())
	if err != nil {
		t.Fatalf("Issue tras el alta asistida: %v", err)
	}
	if err := a.Revoke(ctx, tok.IdpSessionID); err != nil {
		t.Errorf("Revoke: %v", err)
	}

	// Deshabilitado: no inicia sesión (NotAuthorizedException antes del código).
	if err := a.DeshabilitarUsuario(ctx, sub); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Issue(ctx, idp.Credentials{Usuario: usuario, Contrasena: in.contrasena, SegundoFactor: "000000"}, uuid.NewString()); !errors.Is(err, idp.ErrCredencialInvalida) {
		t.Errorf("usuario deshabilitado: esperaba ErrCredencialInvalida, obtuvo %v", err)
	}
}
