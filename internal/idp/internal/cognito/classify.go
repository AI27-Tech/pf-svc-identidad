package cognito

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/smithy-go"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

// Operaciones del adaptador. Son también el valor del atributo `operacion` de la
// telemetría y el sufijo del span.
const (
	opIssue      = "issue"
	opRefresh    = "refresh"
	opRevoke     = "revoke"
	opLinkSesion = "link_sesion"

	// IdpAdmin (E4-T11). No tienen fila en codigosPorOp: el error de la API de
	// Cognito es proveedor_no_disponible, que el gobierno reintenta. Las dos
	// causas permanentes que el adaptador decide él mismo (conflicto de tenant o
	// rol y `sub` inexistente) salen como su propia categoría (DEC-192 #1).
	opCrearUsuario        = "crear_usuario"
	opDeshabilitarUsuario = "deshabilitar_usuario"
	opHabilitarUsuario    = "habilitar_usuario"
	opMoverDeGrupo        = "mover_de_grupo"
	opActualizarNombre    = "actualizar_nombre"
)

// categoria es el resultado clasificado de una operación contra Cognito.
type categoria string

const (
	exito                 categoria = "exito"
	credencialInvalida    categoria = "credencial_invalida"
	refreshInvalido       categoria = "refresh_invalido"
	proveedorNoDisponible categoria = "proveedor_no_disponible"
	// conflicto y usuarioNoEncontrado son causas PERMANENTES de la
	// administración (DEC-192 #1): el gobierno no las reintenta y el panel ve
	// 409 o 404 en vez de "proveedor no disponible".
	conflicto           categoria = "conflicto"
	usuarioNoEncontrado categoria = "usuario_no_encontrado"
	cancelado           categoria = "cancelado"
)

// causa acompaña a proveedor_no_disponible en la telemetría. Lista cerrada.
type causa string

const (
	causaTimeout   causa = "timeout"
	causaRed       causa = "red"
	causaErrorAPI  causa = "error_api"
	causaCuerpoInv causa = "cuerpo_invalido"
	causaNinguna   causa = ""
)

// codigosPorOp es la tabla de clasificación de los códigos de error de Cognito,
// por operación. Lo medido en el spike de E4-T8 (`.scratch/e4-cognito/
// verificacion-dev.md`, fila 13 y 10) está marcado; el resto sale de la
// clasificación propuesta en esa misma nota. Un código que no está en la tabla
// de su operación es proveedor_no_disponible: TooManyRequestsException,
// InternalErrorException, LimitExceededException y los errores de permisos o
// de configuración (pool o cliente inexistente) caen ahí.
//
// Limitación conocida: en Revoke, ResourceNotFoundException cubre tanto "la
// sesión ya no existe" (medido) como un pool inexistente. Con un pool mal
// configurado tampoco hay logins, así que no hay sesiones que revocar.
var codigosPorOp = map[string]map[string]categoria{
	opIssue: {
		"NotAuthorizedException":         credencialInvalida, // medido: contraseña mala, usuario inexistente, usuario deshabilitado
		"CodeMismatchException":          credencialInvalida, // medido: código TOTP malo
		"ExpiredCodeException":           credencialInvalida,
		"UserNotFoundException":          credencialInvalida,
		"PasswordResetRequiredException": credencialInvalida,
		"UserNotConfirmedException":      credencialInvalida,
		// El trigger pretoken rechazó la emisión a propósito (sin rol único, sin
		// tenant o sin sesion_id). Es una negativa, no una caída: 401, no 503.
		// UnexpectedLambdaException e InvalidLambdaResponseException (fallas de la
		// Lambda) siguen como proveedor no disponible.
		"UserLambdaValidationException": credencialInvalida,
	},
	opRefresh: {
		"NotAuthorizedException": refreshInvalido, // medido: refresh basura, revocado o de usuario deshabilitado
		"UserNotFoundException":  refreshInvalido,
		// Rechazo del trigger al refrescar (rol quitado, DEC-091; atributo
		// custom:sesion_id faltante, DEC-188 #1): el frontend debe volver al login.
		"UserLambdaValidationException": refreshInvalido,
	},
	opRevoke: {
		"ResourceNotFoundException": exito, // medido: sesión inexistente o de otro Username; idempotente (P13)
		"UserNotFoundException":     exito,
	},
}

// fallo es un resultado que decide el adaptador sin que Cognito devuelva error
// (entrada vacía, reto no soportado, respuesta sin `sid`). Lleva su categoría.
type fallo struct {
	cat   categoria
	causa causa
}

func (f fallo) Error() string { return string(f.cat) }

// classify asigna una sola categoría al resultado de una operación. La primera
// regla que aplica decide:
//  1. sin error: éxito;
//  2. contexto del llamador cancelado o vencido: cancelado (nunca un centinela);
//  3. presupuesto de la operación agotado: proveedor no disponible (timeout);
//  4. fallo decidido por el adaptador: su categoría;
//  5. error de la API de Cognito: tabla codigosPorOp;
//  6. cualquier otro error (red, DNS, credenciales de AWS): proveedor no disponible.
func classify(op string, callerCtx, callCtx context.Context, err error) (categoria, causa) {
	if err == nil {
		return exito, causaNinguna
	}
	if callerCtx.Err() != nil {
		return cancelado, causaNinguna
	}
	if callCtx.Err() != nil {
		return proveedorNoDisponible, causaTimeout
	}
	var f fallo
	if errors.As(err, &f) {
		return f.cat, f.causa
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		if cat, ok := codigosPorOp[op][apiErr.ErrorCode()]; ok {
			return cat, causaNinguna
		}
		return proveedorNoDisponible, causaErrorAPI
	}
	return proveedorNoDisponible, causaRed
}

// errorDe traduce la categoría al error que ve el llamador. Es el único lugar
// que devuelve los centinelas del puerto. El texto nunca lleva el usuario ni el
// mensaje de Cognito (no enumeración).
func errorDe(op string, cat categoria, callerCtxErr error) error {
	switch cat {
	case exito:
		return nil
	case credencialInvalida:
		return fmt.Errorf("idp/cognito: %s: %w", op, idp.ErrCredencialInvalida)
	case refreshInvalido:
		return fmt.Errorf("idp/cognito: %s: %w", op, idp.ErrRefreshInvalido)
	case conflicto:
		return fmt.Errorf("idp/cognito: %s: %w", op, idp.ErrConflicto)
	case usuarioNoEncontrado:
		return fmt.Errorf("idp/cognito: %s: %w", op, idp.ErrUsuarioNoEncontrado)
	case cancelado:
		if callerCtxErr == nil {
			callerCtxErr = context.Canceled
		}
		return fmt.Errorf("idp/cognito: %s: %w", op, callerCtxErr)
	default:
		return fmt.Errorf("idp/cognito: %s: %w", op, idp.ErrProveedorNoDisponible)
	}
}
