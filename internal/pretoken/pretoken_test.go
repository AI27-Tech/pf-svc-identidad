package pretoken_test

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/AI27-Tech/pf-pkg-contracts/packages/api-client-go/roles"

	"github.com/AI27-Tech/pf-svc-identidad/internal/pretoken"
)

// cargar decodifica una fixture con la forma real del evento V2_0 (campos del
// log del spike de E4-T8: userAttributes, groupConfiguration, scopes, y
// clientMetadata solo en la emisión).
func cargar(t *testing.T, nombre string) pretoken.Evento {
	t.Helper()
	b, err := os.ReadFile("testdata/" + nombre)
	if err != nil {
		t.Fatal(err)
	}
	var ev pretoken.Evento
	if err := json.Unmarshal(b, &ev); err != nil {
		t.Fatalf("la fixture %s no decodifica como evento V2_0: %v", nombre, err)
	}
	return ev
}

type esperado struct {
	tenant, rol, audiencia, sesion, scope string
}

type caso struct {
	nombre  string
	fixture string
	mutar   func(*pretoken.Evento)
	want    *esperado
	wantErr error
}

func TestComponer(t *testing.T) {
	ok := func(rol, audiencia, scope, sesion string) *esperado {
		return &esperado{"tenant-prueba", rol, audiencia, sesion, scope}
	}
	grupos := func(g ...string) func(*pretoken.Evento) {
		return func(ev *pretoken.Evento) { ev.Request.GroupConfiguration.GroupsToOverride = g }
	}
	origen := func(s string) func(*pretoken.Evento) {
		return func(ev *pretoken.Evento) { ev.TriggerSource = s }
	}

	casos := []caso{
		// triggerSource
		{"emision", "autenticacion.json", nil, ok("cliente", "Cliente", "ai27/portal", "ses-emision"), nil},
		{"refresco", "refresco.json", nil, ok("cliente", "Cliente", "ai27/portal", "ses-atributo"), nil},
		{"cambio de contrasena temporal", "autenticacion.json", origen("TokenGeneration_NewPasswordChallenge"), ok("cliente", "Cliente", "ai27/portal", "ses-emision"), nil},
		{"login administrado", "autenticacion.json", origen("TokenGeneration_HostedAuth"), nil, pretoken.ErrOrigen},
		{"client credentials", "autenticacion.json", origen("TokenGeneration_ClientCredentials"), nil, pretoken.ErrOrigen},
		{"dispositivo", "autenticacion.json", origen("TokenGeneration_AuthenticateDevice"), nil, pretoken.ErrOrigen},
		{"origen vacio", "autenticacion.json", origen(""), nil, pretoken.ErrOrigen},
		{"evento V1", "autenticacion.json", func(ev *pretoken.Evento) { ev.Version = "1" }, nil, pretoken.ErrVersion},

		// grupos
		{"dos grupos de rol", "autenticacion.json", grupos("cliente", "monitorista"), nil, pretoken.ErrRolNoUnico},
		{"sin grupos", "autenticacion.json", grupos(), nil, pretoken.ErrRolNoUnico},
		{"solo grupo que no es rol", "autenticacion.json", grupos("beta-testers"), nil, pretoken.ErrRolNoUnico},
		{"grupo que no es rol mas uno de rol", "autenticacion.json", grupos("beta-testers", "supervisor", "Cliente"), ok("supervisor", "Interno", "ai27/interno", "ses-emision"), nil},

		// P10: clientMetadata no decide rol, audiencia ni tenant
		{"clientMetadata con audiencia y rol inyectados", "autenticacion.json", func(ev *pretoken.Evento) {
			ev.Request.ClientMetadata["audiencia"] = "Interno"
			ev.Request.ClientMetadata["rol"] = "administrador"
			ev.Request.ClientMetadata["tenant_id"] = "tenant-ajeno"
		}, ok("cliente", "Cliente", "ai27/portal", "ses-emision"), nil},

		// sesion_id (DEC-188 #1)
		{"clientMetadata gana al atributo", "autenticacion.json", func(ev *pretoken.Evento) {
			ev.Request.UserAttributes["custom:sesion_id"] = "ses-atributo"
		}, ok("cliente", "Cliente", "ai27/portal", "ses-emision"), nil},
		{"emision sin clientMetadata no hereda el atributo", "autenticacion.json", func(ev *pretoken.Evento) {
			ev.Request.ClientMetadata["sesion_id"] = ""
			ev.Request.UserAttributes["custom:sesion_id"] = "ses-atributo"
		}, nil, pretoken.ErrSinSesion},
		{"refresco ignora clientMetadata inyectado", "refresco.json", func(ev *pretoken.Evento) {
			ev.Request.ClientMetadata = map[string]string{"sesion_id": "ses-inventado"}
		}, ok("cliente", "Cliente", "ai27/portal", "ses-atributo"), nil},
		{"sin sesion_id en emision", "autenticacion.json", func(ev *pretoken.Evento) {
			ev.Request.ClientMetadata = nil
		}, nil, pretoken.ErrSinSesion},
		{"sin sesion_id en refresco", "refresco.json", func(ev *pretoken.Evento) {
			delete(ev.Request.UserAttributes, "custom:sesion_id")
		}, nil, pretoken.ErrSinSesion},

		// tenant y cliente
		{"sin tenant_id", "autenticacion.json", func(ev *pretoken.Evento) {
			delete(ev.Request.UserAttributes, "custom:tenant_id")
		}, nil, pretoken.ErrSinTenant},
		{"tenant_id vacio", "refresco.json", func(ev *pretoken.Evento) {
			ev.Request.UserAttributes["custom:tenant_id"] = ""
		}, nil, pretoken.ErrSinTenant},
		{"sin clientId", "autenticacion.json", func(ev *pretoken.Evento) {
			ev.CallerContext.ClientID = ""
		}, nil, pretoken.ErrSinCliente},
	}

	// Los nueve roles, en emisión y en refresco.
	for _, r := range roles.Todos {
		aud, scope := "Interno", "ai27/interno"
		if r == roles.RolCliente {
			aud, scope = "Cliente", "ai27/portal"
		}
		casos = append(casos,
			caso{"rol " + string(r) + " emision", "autenticacion.json", grupos(string(r)), ok(string(r), aud, scope, "ses-emision"), nil},
			caso{"rol " + string(r) + " refresco", "refresco.json", grupos(string(r)), ok(string(r), aud, scope, "ses-atributo"), nil},
		)
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			ev := cargar(t, c.fixture)
			if c.mutar != nil {
				c.mutar(&ev)
			}
			out, err := pretoken.Componer(ev)
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("error = %v, se esperaba %v", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("error inesperado: %v", err)
			}
			verificarRespuesta(t, out, *c.want)
		})
	}
}

// verificarRespuesta revisa la respuesta ya serializada a JSON, que es lo que
// recibe Cognito: exactamente cinco claims en el access token, el scope de la
// audiencia, la supresión del scope de autoservicio y nada en el ID token.
func verificarRespuesta(t *testing.T, ev pretoken.Evento, w esperado) {
	t.Helper()
	b, err := json.Marshal(ev.Response)
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		ClaimsAndScopeOverrideDetails struct {
			IDTokenGeneration struct {
				ClaimsToAddOrOverride map[string]any `json:"claimsToAddOrOverride"`
			} `json:"idTokenGeneration"`
			AccessTokenGeneration struct {
				ClaimsToAddOrOverride map[string]any `json:"claimsToAddOrOverride"`
				ClaimsToSuppress      []string       `json:"claimsToSuppress"`
				ScopesToAdd           []string       `json:"scopesToAdd"`
				ScopesToSuppress      []string       `json:"scopesToSuppress"`
			} `json:"accessTokenGeneration"`
			GroupOverrideDetails struct {
				GroupsToOverride []string `json:"groupsToOverride"`
			} `json:"groupOverrideDetails"`
		} `json:"claimsAndScopeOverrideDetails"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	d := r.ClaimsAndScopeOverrideDetails
	wantClaims := map[string]any{
		"tenant_id": w.tenant,
		"rol":       w.rol,
		"audiencia": w.audiencia,
		"sesion_id": w.sesion,
		"aud":       "cliente-app-prueba",
	}
	if !reflect.DeepEqual(d.AccessTokenGeneration.ClaimsToAddOrOverride, wantClaims) {
		t.Errorf("claims del access token = %v, se esperaba %v", d.AccessTokenGeneration.ClaimsToAddOrOverride, wantClaims)
	}
	if !reflect.DeepEqual(d.AccessTokenGeneration.ScopesToAdd, []string{w.scope}) {
		t.Errorf("scopesToAdd = %v, se esperaba [%s]", d.AccessTokenGeneration.ScopesToAdd, w.scope)
	}
	if !reflect.DeepEqual(d.AccessTokenGeneration.ScopesToSuppress, []string{"aws.cognito.signin.user.admin"}) {
		t.Errorf("scopesToSuppress = %v", d.AccessTokenGeneration.ScopesToSuppress)
	}
	if len(d.AccessTokenGeneration.ClaimsToSuppress) != 0 {
		t.Errorf("claimsToSuppress = %v, se esperaba vacío", d.AccessTokenGeneration.ClaimsToSuppress)
	}
	if len(d.IDTokenGeneration.ClaimsToAddOrOverride) != 0 {
		t.Errorf("el ID token no debe llevar claims de AI27: %v", d.IDTokenGeneration.ClaimsToAddOrOverride)
	}
	if !reflect.DeepEqual(d.GroupOverrideDetails.GroupsToOverride, ev.Request.GroupConfiguration.GroupsToOverride) {
		t.Errorf("groupsToOverride = %v, se esperaba sin cambio %v", d.GroupOverrideDetails.GroupsToOverride, ev.Request.GroupConfiguration.GroupsToOverride)
	}
}
