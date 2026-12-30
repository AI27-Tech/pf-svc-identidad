package gobierno

import (
	"errors"
	"fmt"
	"testing"

	platformerrors "github.com/AI27-Tech/pf-pkg-platform-go/errors"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

// TestClassifyConservaErrorDePlataforma: un *PlatformError que ya trae su
// categoría y su mensaje (p. ej. el 503 de la revocación en el IdP) sale tal
// cual, aunque su causa envuelta sea un centinela de la tabla (revisión del
// PR #62, errors.go:138).
func TestClassifyConservaErrorDePlataforma(t *testing.T) {
	const msg = "la sesión se revocó localmente pero el IdP no confirmó la revocación"
	orig := platformerrors.NewDegradadoErr(fmt.Errorf("revocar: %w", idp.ErrProveedorNoDisponible), msg)
	var got *platformerrors.PlatformError
	if !errors.As(Classify(fmt.Errorf("desactivar: %w", orig)), &got) || got != orig {
		t.Fatalf("Classify cambió el error de plataforma: %#v", got)
	}
	// Un centinela suelto sigue pasando por la tabla.
	if pe, _ := Classify(idp.ErrProveedorNoDisponible).(*platformerrors.PlatformError); pe == nil || pe.Category != platformerrors.CategoryDegradado {
		t.Fatalf("el centinela suelto debía clasificarse como degradado: %#v", pe)
	}
}
