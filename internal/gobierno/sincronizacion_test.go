package gobierno

import (
	"errors"
	"fmt"
	"testing"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

// Prueba sin Postgres de la política de reintento de la sincronización con el
// IdP: qué se reintenta y qué no (DEC-192 #1). Un error permanente reintentado
// tres veces es tiempo perdido: el segundo intento no va a encontrar lo que el
// primero no encontró.
func TestSincronizarIdpNoReintentaLoPermanente(t *testing.T) {
	casos := map[string]struct {
		err       error
		intentos  int   // llamadas esperadas al IdP
		centinela error // centinela que ve el llamador
	}{
		"conflicto: un intento": {
			fmt.Errorf("idp/cognito: crear_usuario: %w", idp.ErrConflicto), 1, idp.ErrConflicto,
		},
		// Después de guardar, un `sub` que no está en el IdP queda pendiente de
		// sincronizar (409), sin reintento (enmienda de DEC-192 #1).
		"usuario inexistente: un intento y queda pendiente": {
			fmt.Errorf("idp/cognito: mover_de_grupo: %w", idp.ErrUsuarioNoEncontrado), 1, ErrIdpSyncPending,
		},
		"proveedor caído: agota los tres y queda pendiente": {
			fmt.Errorf("idp/cognito: mover_de_grupo: %w", idp.ErrProveedorNoDisponible), maxIntentosIdp, ErrIdpSyncPending,
		},
	}
	for nombre, c := range casos {
		t.Run(nombre, func(t *testing.T) {
			intentos := 0
			s := &servicio{reintentoEspera: func(int) {}}
			err := s.sincronizarIdp(t.Context(), func() error {
				intentos++
				return c.err
			})
			if intentos != c.intentos {
				t.Errorf("intentos = %d; se esperaban %d", intentos, c.intentos)
			}
			if !errors.Is(err, c.centinela) {
				t.Errorf("err = %v; se esperaba %v", err, c.centinela)
			}
			// La causa del IdP sigue en la cadena, para el log y para errors.Is.
			if !errors.Is(err, c.err) {
				t.Errorf("err = %v; perdió la causa %v", err, c.err)
			}
			// Un permanente no debe disfrazarse de "reintenta y sincroniza".
			if c.centinela != ErrIdpSyncPending && errors.Is(err, ErrIdpSyncPending) {
				t.Errorf("err = %v; no debe ser ErrIdpSyncPending", err)
			}
		})
	}
}

// TestSincronizarIdpExitoNoReintenta fija el camino feliz: una sola llamada.
func TestSincronizarIdpExitoNoReintenta(t *testing.T) {
	intentos := 0
	s := &servicio{reintentoEspera: func(int) {}}
	if err := s.sincronizarIdp(t.Context(), func() error { intentos++; return nil }); err != nil {
		t.Fatalf("sincronizarIdp: %v", err)
	}
	if intentos != 1 {
		t.Errorf("intentos = %d; se esperaba 1", intentos)
	}
}
