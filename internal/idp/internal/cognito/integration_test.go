//go:build integration

package cognito

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp/idptest"
)

// La integración corre contra un user pool REAL de Cognito: Essentials, MFA
// TOTP obligatorio, seguimiento de sesiones con MaxPerUser=1, un cliente de
// servidor sin secreto con ADMIN_USER_PASSWORD_AUTH y el trigger de
// pre-generación que pone `sesion_id` (E4-T8, E4-T9). Los datos salen del
// entorno, nunca de un archivo versionado:
//
//	IDENTIDAD_COGNITO_IT_USER_POOL_ID, IDENTIDAD_COGNITO_IT_CLIENT_ID,
//	IDENTIDAD_COGNITO_IT_REGION,
//	IDENTIDAD_COGNITO_IT_USUARIO, IDENTIDAD_COGNITO_IT_CONTRASENA,
//	IDENTIDAD_COGNITO_IT_TOTP (secreto base32 del usuario habilitado),
//	IDENTIDAD_COGNITO_IT_USUARIO_DESHABILITADO,
//	IDENTIDAD_COGNITO_IT_CONTRASENA_DESHABILITADO
//
// Las credenciales de AWS salen de la cadena del SDK (p. ej. AWS_PROFILE). Si
// falta alguna variable, la suite se omite, igual que la de Keycloak cuando no
// hay Docker (DEC-074: la única omisión es no tener el IdP).
type entornoIT struct {
	cfg                     Config
	usuario, contrasena     string
	totp                    string
	deshabilitado, contrasD string
}

func cargarEntornoIT(t *testing.T) entornoIT {
	t.Helper()
	var faltan []string
	v := func(nombre string) string {
		x := os.Getenv("IDENTIDAD_COGNITO_IT_" + nombre)
		if x == "" {
			faltan = append(faltan, "IDENTIDAD_COGNITO_IT_"+nombre)
		}
		return x
	}
	e := entornoIT{
		cfg: Config{
			UserPoolID: v("USER_POOL_ID"),
			ClientID:   v("CLIENT_ID"),
			Region:     v("REGION"),
			Timeout:    10 * time.Second,
		},
		usuario:       v("USUARIO"),
		contrasena:    v("CONTRASENA"),
		totp:          v("TOTP"),
		deshabilitado: v("USUARIO_DESHABILITADO"),
		contrasD:      v("CONTRASENA_DESHABILITADO"),
	}
	if len(faltan) > 0 {
		t.Skipf("sin user pool de Cognito para integración: faltan %s", strings.Join(faltan, ", "))
	}
	return e
}

// --- TOTP (RFC 6238: HMAC-SHA1, 6 dígitos, 30 s, secreto base32) ------------

func totp(secreto string, instante time.Time) (string, error) {
	limpio := strings.ToUpper(strings.TrimRight(strings.ReplaceAll(secreto, " ", ""), "="))
	clave, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(limpio)
	if err != nil {
		return "", fmt.Errorf("secreto TOTP no es base32: %w", err)
	}
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(instante.Unix()/30))
	mac := hmac.New(sha1.New, clave)
	mac.Write(buf[:])
	s := mac.Sum(nil)
	o := s[len(s)-1] & 0x0f
	n := (uint32(s[o]&0x7f)<<24 | uint32(s[o+1])<<16 | uint32(s[o+2])<<8 | uint32(s[o+3])) % 1000000
	return fmt.Sprintf("%06d", n), nil
}

// TestTOTPVectorRFC6238 fija la implementación con el vector del apéndice B del
// RFC 6238 (SHA1, T=59 s → 94287082, últimos 6 dígitos 287082).
func TestTOTPVectorRFC6238(t *testing.T) {
	secreto := base32.StdEncoding.EncodeToString([]byte("12345678901234567890"))
	got, err := totp(secreto, time.Unix(59, 0))
	if err != nil || got != "287082" {
		t.Fatalf("totp = %q, %v; se esperaba 287082", got, err)
	}
}

// ventanas reparte códigos TOTP sin repetir ventana: Cognito no acepta el mismo
// código dos veces. Una ventana se marca usada solo cuando una emisión la
// consumió (éxito); un rechazo por contraseña no la gasta.
type ventanas struct {
	mu    sync.Mutex
	usada int64
}

const margenVentana = 3 * time.Second

func (v *ventanas) codigo(t *testing.T, secreto string) (string, int64) {
	t.Helper()
	for {
		v.mu.Lock()
		ahora := time.Now()
		w := ahora.Unix() / 30
		restante := 30*time.Second - time.Duration(ahora.UnixNano()%int64(30*time.Second))
		if v.usada == 0 {
			v.usada = w // la ventana actual pudo gastarla una corrida anterior
		}
		if w != v.usada && restante >= margenVentana {
			v.mu.Unlock()
			c, err := totp(secreto, ahora)
			if err != nil {
				t.Fatal(err)
			}
			return c, w
		}
		v.mu.Unlock()
		time.Sleep(restante)
	}
}

func (v *ventanas) marcar(w int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if w > v.usada {
		v.usada = w
	}
}

// marcadorTOTP en SegundoFactor pide al envoltorio un código fresco en el
// momento de emitir, para que la suite de contrato pueda copiar la credencial.
const marcadorTOTP = "totp-fresco"

// conTOTP envuelve el adaptador y sustituye el marcador por un código vigente.
type conTOTP struct {
	idp.IdentityProvider
	t       *testing.T
	secreto string
	v       *ventanas
}

func (p conTOTP) Issue(ctx context.Context, cred idp.Credentials, sesionID string) (idp.Token, error) {
	if cred.SegundoFactor != marcadorTOTP || ctx.Err() != nil {
		return p.IdentityProvider.Issue(ctx, cred, sesionID)
	}
	codigo, w := p.v.codigo(p.t, p.secreto)
	cred.SegundoFactor = codigo
	tok, err := p.IdentityProvider.Issue(ctx, cred, sesionID)
	if err == nil {
		p.v.marcar(w)
	}
	return tok, err
}

var ventanasIT = &ventanas{}

func nuevoAdaptadorIT(t *testing.T, e entornoIT) *adapter {
	t.Helper()
	a, err := New(e.cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

func (e entornoIT) cred() idp.Credentials {
	return idp.Credentials{Usuario: e.usuario, Contrasena: e.contrasena, SegundoFactor: marcadorTOTP}
}

// claimsDe decodifica el payload del access token para leer los claims que la
// prueba verifica.
func claimsDe(t *testing.T, access string) map[string]any {
	t.Helper()
	partes := strings.Split(access, ".")
	if len(partes) != 3 {
		t.Fatalf("access token no es JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(partes[1])
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	var c map[string]any
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("payload: %v", err)
	}
	return c
}

// TestContratoCognito corre la suite de contrato del puerto contra el pool real.
// Con MaxPerUser=1 cada emisión cierra la sesión anterior del mismo usuario, y
// cada subprueba es independiente, así que no se pisan.
func TestContratoCognito(t *testing.T) {
	e := cargarEntornoIT(t)
	nueva := func(t *testing.T) (idp.IdentityProvider, idp.Credentials) {
		return conTOTP{IdentityProvider: nuevoAdaptadorIT(t, e), t: t, secreto: e.totp, v: ventanasIT}, e.cred()
	}
	t.Run("Ejecutar", func(t *testing.T) { idptest.Ejecutar(t, nueva) })
	t.Run("Categorias", func(t *testing.T) { idptest.Categorias(t, nueva) })
}

// TestSesionCognito recorre el ciclo de una sesión contra el pool real:
// emisión con el `sesion_id` de AI27 (DEC-083 #1, DEC-188 #1), IdpSessionID con
// el `sid` del token (DEC-083 #2), LinkSesion y refresco con el mismo
// `sesion_id`, revocación efectiva e idempotente (P13).
func TestSesionCognito(t *testing.T) {
	e := cargarEntornoIT(t)
	a := nuevoAdaptadorIT(t, e)
	prov := conTOTP{IdentityProvider: a, t: t, secreto: e.totp, v: ventanasIT}
	ctx := context.Background()

	sesionID := uuid.NewString()
	tok, err := prov.Issue(ctx, e.cred(), sesionID)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	c := claimsDe(t, tok.AccessToken)
	if c["sesion_id"] != sesionID {
		t.Errorf("claim sesion_id = %v, se esperaba el que generó identidad (%s)", c["sesion_id"], sesionID)
	}
	if want := fmt.Sprintf("%v:%v", c["username"], c["sid"]); tok.IdpSessionID != want {
		t.Errorf("IdpSessionID = %q, se esperaba username:sid del token (%q)", tok.IdpSessionID, want)
	}
	if tok.RefreshToken == "" || !tok.ExpiraEn.After(time.Now()) {
		t.Errorf("token incompleto: refresh vacío=%v, expira=%v", tok.RefreshToken == "", tok.ExpiraEn)
	}

	if err := a.LinkSesion(ctx, tok.IdpSessionID, sesionID); err != nil {
		t.Fatalf("LinkSesion: %v", err)
	}

	ref, err := a.Refresh(ctx, tok.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	cr := claimsDe(t, ref.AccessToken)
	if cr["sesion_id"] != sesionID {
		t.Errorf("tras refrescar, sesion_id = %v, se esperaba %s (atributo custom:sesion_id)", cr["sesion_id"], sesionID)
	}
	if ref.IdpSessionID != tok.IdpSessionID {
		t.Errorf("el IdpSessionID cambió al refrescar: %q → %q", tok.IdpSessionID, ref.IdpSessionID)
	}
	if ref.RefreshToken != tok.RefreshToken {
		t.Error("Refresh debía devolver el mismo refresh token (Cognito no rota)")
	}

	if err := a.Revoke(ctx, tok.IdpSessionID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	// El spike midió el corte en 0.5 s; se da un margen de 10 s.
	limite := time.Now().Add(10 * time.Second)
	for {
		_, err = a.Refresh(ctx, tok.RefreshToken)
		if errors.Is(err, idp.ErrRefreshInvalido) || time.Now().After(limite) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !errors.Is(err, idp.ErrRefreshInvalido) {
		t.Fatalf("tras Revoke, Refresh debía dar ErrRefreshInvalido, dio %v", err)
	}
	if err := a.Revoke(ctx, tok.IdpSessionID); err != nil {
		t.Errorf("segundo Revoke (idempotente) devolvió %v", err)
	}
}

// TestRechazosCognito verifica la clasificación de errores contra Cognito con
// la credencial completa (con código), para que los rechazos sí lleguen al pool:
// contraseña mala, usuario inexistente y usuario deshabilitado dan el mismo
// error y el mismo texto (no enumeración); código malo, ErrCredencialInvalida.
func TestRechazosCognito(t *testing.T) {
	e := cargarEntornoIT(t)
	a := nuevoAdaptadorIT(t, e)
	ctx := context.Background()

	textos := map[string]string{}
	casos := map[string]idp.Credentials{
		"contraseña mala":       {Usuario: e.usuario, Contrasena: e.contrasena + "-mala", SegundoFactor: "000000"},
		"usuario inexistente":   {Usuario: "no-existe-" + uuid.NewString(), Contrasena: e.contrasena, SegundoFactor: "000000"},
		"usuario deshabilitado": {Usuario: e.deshabilitado, Contrasena: e.contrasD, SegundoFactor: "000000"},
	}
	for nombre, cred := range casos {
		tok, err := a.Issue(ctx, cred, uuid.NewString())
		if !errors.Is(err, idp.ErrCredencialInvalida) || tok.AccessToken != "" {
			t.Errorf("%s: esperaba ErrCredencialInvalida sin token, obtuvo %v", nombre, err)
			continue
		}
		textos[nombre] = err.Error()
	}
	for nombre, txt := range textos {
		if txt != textos["contraseña mala"] {
			t.Errorf("%s produce un texto distinto (%q vs %q): revelaría la causa", nombre, txt, textos["contraseña mala"])
		}
	}

	// Código malo: el que no corresponde a la ventana actual.
	bueno, _ := totp(e.totp, time.Now())
	malo := "000000"
	if bueno == malo {
		malo = "111111"
	}
	_, err := a.Issue(ctx, idp.Credentials{Usuario: e.usuario, Contrasena: e.contrasena, SegundoFactor: malo}, uuid.NewString())
	if !errors.Is(err, idp.ErrCredencialInvalida) {
		t.Errorf("código TOTP malo: esperaba ErrCredencialInvalida, obtuvo %v", err)
	}

	if _, err := a.Refresh(ctx, "refresh-basura"); !errors.Is(err, idp.ErrRefreshInvalido) {
		t.Errorf("refresh basura: esperaba ErrRefreshInvalido, obtuvo %v", err)
	}
	if err := a.Revoke(ctx, e.usuario+":tkn0000000000000000000000000"); err != nil {
		t.Errorf("Revoke de una sesión inexistente debía ser éxito, obtuvo %v", err)
	}
}

// TestProbeCognito verifica que la sonda alcanza el documento OIDC del pool real.
func TestProbeCognito(t *testing.T) {
	e := cargarEntornoIT(t)
	p, err := NewProbe(e.cfg)
	if err != nil {
		t.Fatalf("NewProbe: %v", err)
	}
	if err := p(context.Background()); err != nil {
		t.Fatalf("sonda contra el pool real: %v", err)
	}
}
