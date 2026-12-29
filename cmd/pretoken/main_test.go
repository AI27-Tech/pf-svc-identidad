package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/AI27-Tech/pf-svc-identidad/internal/pretoken"
)

// TestManejadorLog verifica la línea de log por invocación: una sola línea JSON
// con triggerSource, resultado, latencia y, si se rechaza, el motivo. No lleva
// el usuario, su tenant ni su sesión.
func TestManejadorLog(t *testing.T) {
	b, err := os.ReadFile("../../internal/pretoken/testdata/autenticacion.json")
	if err != nil {
		t.Fatal(err)
	}

	casos := []struct {
		nombre    string
		mutar     func(*pretoken.Evento)
		resultado string
		llaves    []string
		wantErr   error
	}{
		{"emitido", nil, "emitido", []string{"latencia_ms", "level", "msg", "resultado", "time", "triggerSource"}, nil},
		{"rechazado", func(ev *pretoken.Evento) { ev.Request.GroupConfiguration.GroupsToOverride = nil },
			"rechazado", []string{"latencia_ms", "level", "motivo", "msg", "resultado", "time", "triggerSource"}, pretoken.ErrRolNoUnico},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			var ev pretoken.Evento
			if err := json.Unmarshal(b, &ev); err != nil {
				t.Fatal(err)
			}
			if c.mutar != nil {
				c.mutar(&ev)
			}
			var buf bytes.Buffer
			_, err := manejador(slog.New(slog.NewJSONHandler(&buf, nil)))(context.Background(), ev)
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("error = %v, se esperaba %v", err, c.wantErr)
			}

			linea := buf.String()
			if strings.Count(linea, "\n") != 1 {
				t.Fatalf("se esperaba una sola línea de log, hubo: %q", linea)
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(linea), &m); err != nil {
				t.Fatalf("el log no es JSON: %v", err)
			}
			var llaves []string
			for k := range m {
				llaves = append(llaves, k)
			}
			sort.Strings(llaves)
			if !reflect.DeepEqual(llaves, c.llaves) {
				t.Errorf("llaves del log = %v, se esperaba %v", llaves, c.llaves)
			}
			if m["resultado"] != c.resultado || m["triggerSource"] != "TokenGeneration_Authentication" {
				t.Errorf("log = %v", m)
			}
			for _, dato := range []string{"usuario-prueba", "tenant-prueba", "ses-emision", "00000000-0000-4000-8000-000000000001"} {
				if strings.Contains(linea, dato) {
					t.Errorf("el log filtra %q: %s", dato, linea)
				}
			}
		})
	}
}
