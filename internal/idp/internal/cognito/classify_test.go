package cognito

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/aws/smithy-go"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

// errAPI simula un error de la API de Cognito con su código, como lo entrega el
// SDK (envuelto en un error de operación).
func errAPI(codigo string) error {
	return fmt.Errorf("operation error Cognito Identity Provider: %w", &smithy.GenericAPIError{Code: codigo, Message: "mensaje de Cognito"})
}

// TestClasificacionDeErrores fija la tabla de E4-T8 (verificacion-dev.md, fila
// 13 y la clasificación propuesta) contra el centinela que ve el llamador.
func TestClasificacionDeErrores(t *testing.T) {
	casos := []struct {
		op     string
		err    error
		quiere error // centinela esperado; nil = éxito
	}{
		{opIssue, errAPI("NotAuthorizedException"), idp.ErrCredencialInvalida},
		{opIssue, errAPI("CodeMismatchException"), idp.ErrCredencialInvalida},
		{opIssue, errAPI("ExpiredCodeException"), idp.ErrCredencialInvalida},
		{opIssue, errAPI("UserNotFoundException"), idp.ErrCredencialInvalida},
		{opIssue, errAPI("PasswordResetRequiredException"), idp.ErrCredencialInvalida},
		{opIssue, errAPI("UserNotConfirmedException"), idp.ErrCredencialInvalida},
		{opIssue, errAPI("UserLambdaValidationException"), idp.ErrCredencialInvalida}, // rechazo deliberado del trigger
		{opIssue, errAPI("UnexpectedLambdaException"), idp.ErrProveedorNoDisponible},  // falla de la Lambda
		{opIssue, errAPI("TooManyRequestsException"), idp.ErrProveedorNoDisponible},
		{opIssue, errAPI("InternalErrorException"), idp.ErrProveedorNoDisponible},
		{opIssue, errAPI("LimitExceededException"), idp.ErrProveedorNoDisponible},
		{opIssue, errAPI("ResourceNotFoundException"), idp.ErrProveedorNoDisponible}, // pool o cliente mal configurado
		{opIssue, errAPI("AccessDeniedException"), idp.ErrProveedorNoDisponible},     // rol IAM sin permiso
		{opIssue, errors.New("dial tcp: no such host"), idp.ErrProveedorNoDisponible},
		{opRefresh, errAPI("NotAuthorizedException"), idp.ErrRefreshInvalido},
		{opRefresh, errAPI("UserNotFoundException"), idp.ErrRefreshInvalido},
		{opRefresh, errAPI("UserLambdaValidationException"), idp.ErrRefreshInvalido}, // rol quitado o sin sesion_id
		{opRefresh, errAPI("TooManyRequestsException"), idp.ErrProveedorNoDisponible},
		{opRevoke, errAPI("ResourceNotFoundException"), nil},
		{opRevoke, errAPI("UserNotFoundException"), nil},
		{opRevoke, errAPI("NotAuthorizedException"), idp.ErrProveedorNoDisponible},
		{opLinkSesion, errAPI("UserNotFoundException"), idp.ErrProveedorNoDisponible},
		{opIssue, fallo{cat: credencialInvalida}, idp.ErrCredencialInvalida},
		{opIssue, fallo{cat: proveedorNoDisponible, causa: causaCuerpoInv}, idp.ErrProveedorNoDisponible},
		{opIssue, nil, nil},
	}
	ctx := context.Background()
	for _, c := range casos {
		cat, _ := classify(c.op, ctx, ctx, c.err)
		got := errorDe(c.op, cat, nil)
		if c.quiere == nil {
			if got != nil {
				t.Errorf("%s %v: esperaba éxito, obtuvo %v", c.op, c.err, got)
			}
			continue
		}
		if !errors.Is(got, c.quiere) {
			t.Errorf("%s %v: esperaba %v, obtuvo %v", c.op, c.err, c.quiere, got)
		}
	}
}

func TestClasificacionContexto(t *testing.T) {
	cancelado, cancel := context.WithCancel(context.Background())
	cancel()
	cat, _ := classify(opIssue, cancelado, cancelado, errors.New("canceled"))
	err := errorDe(opIssue, cat, cancelado.Err())
	if !errors.Is(err, context.Canceled) || errors.Is(err, idp.ErrProveedorNoDisponible) {
		t.Errorf("llamador cancelado: esperaba context.Canceled sin centinela, obtuvo %v", err)
	}

	vencido, cancel2 := context.WithTimeout(context.Background(), 0)
	defer cancel2()
	cat, c := classify(opIssue, context.Background(), vencido, errors.New("deadline"))
	if cat != proveedorNoDisponible || c != causaTimeout {
		t.Errorf("presupuesto agotado: esperaba (proveedor_no_disponible, timeout), obtuvo (%s, %s)", cat, c)
	}
}

// El mensaje de Cognito (que distingue "User is disabled" de "Incorrect
// username or password") nunca llega al texto del error.
func TestErrorNoFiltraElMensajeDeCognito(t *testing.T) {
	ctx := context.Background()
	cat, _ := classify(opIssue, ctx, ctx, errAPI("NotAuthorizedException"))
	if got := errorDe(opIssue, cat, nil).Error(); got != "idp/cognito: issue: idp: credencial inválida" {
		t.Errorf("texto del error = %q", got)
	}
}
