package cognito

import (
	"encoding/base64"
	"strings"
	"testing"
)

const sidDePrueba = "tkn0prueba0000000000000000x1" // sintético, con la forma medida en E4-T8 (28 caracteres)

func TestIdpSessionIDIdaYVuelta(t *testing.T) {
	for _, usuario := range []string{"spike-alta3", "correo@ejemplo.com", "con:dos:puntos"} {
		id, err := encodeIdpSessionID(usuario, sidDePrueba)
		if err != nil {
			t.Fatalf("encode(%q): %v", usuario, err)
		}
		u, s, err := parseIdpSessionID(id)
		if err != nil {
			t.Fatalf("parse(%q): %v", id, err)
		}
		if u != usuario || s != sidDePrueba {
			t.Errorf("parse(%q) = (%q, %q), se esperaba (%q, %q)", id, u, s, usuario, sidDePrueba)
		}
	}
	if id, _ := encodeIdpSessionID("spike-alta3", sidDePrueba); id != "spike-alta3:"+sidDePrueba {
		t.Errorf("forma del IdpSessionID = %q", id)
	}
}

func TestParseIdpSessionIDRechazaLoQueNoEmiteElAdaptador(t *testing.T) {
	casos := map[string]string{
		"vacío":                    "",
		"sin separador":            "sesion-de-prueba",
		"session_state keycloak":   "5f0c8c3e-2f7b-4f43-9b8e-0e0c5f7d9a11",
		"sin usuario":              ":" + sidDePrueba,
		"sid corto":                "u:tkn123",
		"sid con mayúsculas":       "u:TKN0PRUEBA0000000000000000X1",
		"sid con guion":            "u:tkn-6sc5ve2yd5km45w4kjn2v8h",
		"sid vacío":                "u:",
		"sid al inicio (al revés)": sidDePrueba + ":u",
	}
	for nombre, id := range casos {
		if _, _, err := parseIdpSessionID(id); err == nil {
			t.Errorf("%s: parse(%q) debió fallar", nombre, id)
		}
	}
}

func TestEncodeIdpSessionIDRechazaPartesInvalidas(t *testing.T) {
	if _, err := encodeIdpSessionID("", sidDePrueba); err == nil {
		t.Error("sin usuario debió fallar")
	}
	if _, err := encodeIdpSessionID("u", ""); err == nil {
		t.Error("sin sid debió fallar (pool sin seguimiento de sesiones)")
	}
}

// jwtDePrueba arma un JWT sin firma válida con el payload dado. El adaptador no
// verifica la firma (ver leerClaimsSesion), así que basta para probar la lectura.
func jwtDePrueba(payload string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"RS256"}`)) + "." + enc([]byte(payload)) + ".firma"
}

func TestLeerClaimsSesion(t *testing.T) {
	c, err := leerClaimsSesion(jwtDePrueba(`{"sid":"` + sidDePrueba + `","username":"spike-alta3","sesion_id":"x"}`))
	if err != nil {
		t.Fatalf("leerClaimsSesion: %v", err)
	}
	if c.Sid != sidDePrueba || c.Username != "spike-alta3" {
		t.Errorf("claims = %+v", c)
	}
	for _, malo := range []string{"", "a.b", "a.%%%.c", strings.Join([]string{"a", base64.RawURLEncoding.EncodeToString([]byte("no-json")), "c"}, ".")} {
		if _, err := leerClaimsSesion(malo); err == nil {
			t.Errorf("leerClaimsSesion(%q) debió fallar", malo)
		}
	}
}
