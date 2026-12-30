package kc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

// Pruebas sin Keycloak real de la clasificación de errores de IdpAdmin
// (DEC-192 #1): el 409 al crear es ErrConflicto y el 404 sobre el `sub` es
// ErrUsuarioNoEncontrado. Las dos son permanentes, así que NO pueden salir como
// ErrProveedorNoDisponible: el gobierno las reintentaría tres veces sin que
// converjan y el panel vería `idp_sync_pending`.

const subKC = "7b2d2f66-1f1a-4a31-9a2e-2c6e1a0f0001"

// servidorUsuarios simula la API de administración de usuarios y grupos de
// Keycloak. `status` es el código que responde a la operación sobre el usuario
// (POST /users o PUT /users/{id}…); 0 significa éxito.
type servidorUsuarios struct {
	srv        *httptest.Server
	statusPOST int
	statusPUT  int
	// existente es el cuerpo de GET /users?username=… ("" = ningún usuario) y
	// grupos el de GET /users/{id}/groups. Se fijan antes de la primera llamada.
	existente string
	grupos    string
	// escrituras cuenta POST /users y todo PUT o DELETE sobre un usuario.
	escrituras atomic.Int32
}

func nuevoServidorUsuarios(statusPOST, statusPUT int) *servidorUsuarios {
	su := &servidorUsuarios{statusPOST: statusPOST, statusPUT: statusPUT}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"access_token":"svc-token","expires_in":300,"token_type":"Bearer"}`)
	})
	// Catálogo de grupos: el grupo del rol existe, para que un 404 al mover de
	// grupo solo pueda venir del usuario.
	mux.HandleFunc("/groups", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[{"id":"g-1","name":"monitorista"},{"id":"g-2","name":"supervisor"}]`)
	})
	mux.HandleFunc("/users", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if su.existente == "" {
				fmt.Fprint(w, `[]`) // ningún usuario con ese username: el alta sigue a POST
				return
			}
			fmt.Fprint(w, su.existente)
			return
		}
		su.escrituras.Add(1)
		if su.statusPOST != 0 {
			w.WriteHeader(su.statusPOST)
			return
		}
		w.Header().Set("Location", "https://kc.test/users/"+subKC)
		w.WriteHeader(http.StatusCreated)
	})
	// Cualquier operación sobre un usuario concreto: PUT /users/{id} y
	// PUT|DELETE /users/{id}/groups/{gid}.
	mux.HandleFunc("/users/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/groups") {
			fmt.Fprint(w, su.grupos)
			return
		}
		su.escrituras.Add(1)
		if su.statusPUT != 0 {
			w.WriteHeader(su.statusPUT)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	su.srv = httptest.NewServer(mux)
	return su
}

func (su *servidorUsuarios) adaptador(t *testing.T) *adapter {
	t.Helper()
	cfg := configValida()
	cfg.TokenURL = su.srv.URL + "/token"
	cfg.AdminSessionsURL = su.srv.URL + "/sessions"
	cfg.AdminUsersURL = su.srv.URL + "/users"
	cfg.AdminGroupsURL = su.srv.URL + "/groups"
	cfg.HTTPClient = su.srv.Client()
	cfg.Timeout = 5 * time.Second
	a, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return a
}

func (su *servidorUsuarios) cerrar() { su.srv.Close() }

// TestAdminConflictoAlCrear: Keycloak responde 409 al crear (el identificador ya
// está tomado por otro usuario), así que no es la misma alta y reintentar no
// converge.
func TestAdminConflictoAlCrear(t *testing.T) {
	su := nuevoServidorUsuarios(http.StatusConflict, 0)
	defer su.cerrar()

	sub, err := su.adaptador(t).CrearUsuario(context.Background(), idp.NuevoUsuario{
		Usuario: "ana@ai27.mx", Nombre: "Ana", TenantID: "tenant-a", Rol: "monitorista",
	})
	if !errors.Is(err, idp.ErrConflicto) || sub != "" {
		t.Errorf("CrearUsuario = %q, %v; se esperaba ErrConflicto sin sub", sub, err)
	}
	if errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("el conflicto no debe ser ErrProveedorNoDisponible: %v", err)
	}
}

// TestAdminUsuarioNoEncontrado: con un 404 sobre el usuario, cada operación que
// recibe un `sub` devuelve ErrUsuarioNoEncontrado.
func TestAdminUsuarioNoEncontrado(t *testing.T) {
	ops := map[string]func(a *adapter) error{
		"DeshabilitarUsuario": func(a *adapter) error { return a.DeshabilitarUsuario(context.Background(), subKC) },
		"HabilitarUsuario":    func(a *adapter) error { return a.HabilitarUsuario(context.Background(), subKC) },
		"ActualizarNombre":    func(a *adapter) error { return a.ActualizarNombre(context.Background(), subKC, "Ana B") },
		// Quitar de un grupo tolera el 404 (idempotente), así que lo detecta el
		// paso de agregar.
		"MoverDeGrupo": func(a *adapter) error {
			return a.MoverDeGrupo(context.Background(), subKC, "monitorista", "supervisor")
		},
	}
	for nombre, llamar := range ops {
		t.Run(nombre, func(t *testing.T) {
			su := nuevoServidorUsuarios(0, http.StatusNotFound)
			defer su.cerrar()
			err := llamar(su.adaptador(t))
			if !errors.Is(err, idp.ErrUsuarioNoEncontrado) {
				t.Errorf("%s: esperaba ErrUsuarioNoEncontrado, obtuvo %v", nombre, err)
			}
			if errors.Is(err, idp.ErrProveedorNoDisponible) {
				t.Errorf("%s: no debe ser ErrProveedorNoDisponible (el gobierno lo reintentaría): %v", nombre, err)
			}
		})
	}
}

// TestAdminOtroErrorSigueSiendoReintentable: un 500 de Keycloak conserva
// ErrProveedorNoDisponible, que es lo que el gobierno sí debe reintentar.
func TestAdminOtroErrorSigueSiendoReintentable(t *testing.T) {
	su := nuevoServidorUsuarios(http.StatusInternalServerError, http.StatusInternalServerError)
	defer su.cerrar()
	a := su.adaptador(t)

	if _, err := a.CrearUsuario(context.Background(), idp.NuevoUsuario{
		Usuario: "ana@ai27.mx", Nombre: "Ana", TenantID: "tenant-a", Rol: "monitorista",
	}); !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("CrearUsuario con 500: esperaba ErrProveedorNoDisponible, obtuvo %v", err)
	}
	if err := a.DeshabilitarUsuario(context.Background(), subKC); !errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("DeshabilitarUsuario con 500: esperaba ErrProveedorNoDisponible, obtuvo %v", err)
	}
}

// TestAdminAltaExitosaDevuelveElSub fija el camino feliz, para que las pruebas
// de error de arriba no pasen por un alta que nunca funciona.
func TestAdminAltaExitosaDevuelveElSub(t *testing.T) {
	su := nuevoServidorUsuarios(0, 0)
	defer su.cerrar()

	sub, err := su.adaptador(t).CrearUsuario(context.Background(), idp.NuevoUsuario{
		Usuario: "ana@ai27.mx", Nombre: "Ana", TenantID: "tenant-a", Rol: "monitorista",
	})
	if err != nil || sub != subKC {
		t.Errorf("CrearUsuario = %q, %v; se esperaba %q sin error", sub, err, subKC)
	}
	// Usuario nuevo: POST /users y PUT del grupo, sin leer grupos de nadie.
	if got := su.escrituras.Load(); got != 2 {
		t.Errorf("escrituras en Keycloak = %d; se esperaban 2 (crear y agregar al grupo)", got)
	}
}

// usuarioExistente es la respuesta de GET /users?username=… para un usuario de
// tenant-a, con la forma de la representación completa de Keycloak.
const usuarioExistente = `[{"id":"` + subKC + `","username":"ana@ai27.mx","attributes":{"tenant_id":["tenant-a"]}}]`

// TestAdminAltaDeUsuarioExistente fija la rama idempotente del alta contra la
// regla de Cognito (DEC-192 #1): el usuario que ya existe se reutiliza solo si es
// la misma alta; con otro tenant u otro rol es ErrConflicto y no se toca.
func TestAdminAltaDeUsuarioExistente(t *testing.T) {
	alta := idp.NuevoUsuario{Usuario: "ana@ai27.mx", Nombre: "Ana", TenantID: "tenant-a", Rol: "monitorista"}
	casos := []struct {
		nombre     string
		existente  string
		grupos     string
		conflicto  bool
		escrituras int32 // PUT del grupo cuando falta; ninguna en conflicto
	}{
		{"mismo tenant y rol", usuarioExistente, `[{"id":"g-1","name":"monitorista"}]`, false, 0},
		{"mismo tenant sin grupo", usuarioExistente, `[]`, false, 1},
		{"tenant distinto", strings.Replace(usuarioExistente, "tenant-a", "tenant-b", 1), `[{"id":"g-1","name":"monitorista"}]`, true, 0},
		{"tenant con dos valores", strings.Replace(usuarioExistente, `["tenant-a"]`, `["tenant-a","tenant-b"]`, 1), `[{"id":"g-1","name":"monitorista"}]`, true, 0},
		{"sin tenant", `[{"id":"` + subKC + `","username":"ana@ai27.mx"}]`, `[{"id":"g-1","name":"monitorista"}]`, true, 0},
		{"rol distinto", usuarioExistente, `[{"id":"g-2","name":"supervisor"}]`, true, 0},
		{"rol pedido y otro", usuarioExistente, `[{"id":"g-1","name":"monitorista"},{"id":"g-2","name":"supervisor"}]`, true, 0},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			su := nuevoServidorUsuarios(0, 0)
			defer su.cerrar()
			su.existente, su.grupos = c.existente, c.grupos

			sub, err := su.adaptador(t).CrearUsuario(context.Background(), alta)
			if c.conflicto {
				if !errors.Is(err, idp.ErrConflicto) || sub != "" {
					t.Errorf("CrearUsuario = %q, %v; se esperaba ErrConflicto sin sub", sub, err)
				}
			} else if err != nil || sub != subKC {
				t.Errorf("CrearUsuario = %q, %v; se esperaba %q (idempotente)", sub, err, subKC)
			}
			if got := su.escrituras.Load(); got != c.escrituras {
				t.Errorf("escrituras en Keycloak = %d; se esperaban %d", got, c.escrituras)
			}
		})
	}
}
