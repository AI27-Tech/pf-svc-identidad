package gobierno

import (
	stderrors "errors"

	platformerrors "github.com/AI27-Tech/pf-pkg-platform-go/errors"

	"github.com/AI27-Tech/pf-svc-identidad/internal/autorizacion"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

// Errores centinela del dominio de gobierno. Reusan, donde aplica, los del
// paquete autorizacion (ErrSujetoDuplicado, ErrAsignacionDuplicada,
// ErrRolFueraDeCatalogo) y el ErrSujetoUnresolved de internal/sesion. Classify
// los traduce a la taxonomía de la plataforma con su `codigo` de máquina.
var (
	// ErrSujetoYaTieneRol: se intentó una asignación inicial sobre un sujeto que
	// ya tiene un rol activo. Para cambiar el rol se usa ReemplazarRol (C2/G-5).
	// El repositorio traduce a este centinela la violación del índice
	// asignacion_rol_un_activo_idx (23505) en una asignación inicial.
	ErrSujetoYaTieneRol = stderrors.New("el sujeto ya tiene un rol activo")

	// ErrSujetoSinRol: se intentó un reemplazo sobre un sujeto que no tiene rol
	// activo. Un reemplazo exige un rol anterior que revocar; si no lo hay, se
	// usa AsignarRolInicial.
	ErrSujetoSinRol = stderrors.New("el sujeto no tiene un rol activo que reemplazar")

	// ErrSujetoDesactivado: se intentó asignar o reemplazar el rol de un sujeto
	// desactivado. No se asigna rol a un sujeto inactivo (C2/G-5).
	ErrSujetoDesactivado = stderrors.New("el sujeto está desactivado")

	// ErrUltimoAdministrador: un administrador intentó quitarse el rol o
	// desactivarse siendo el último administrador activo. Se rechaza para no
	// dejar el sistema sin administración (G-7; no existe una cuestión "C7",
	// las decisiones tomadas van de C1 a C6).
	ErrUltimoAdministrador = stderrors.New("no se puede dejar el sistema sin administrador activo")

	// ErrCruceAudiencia: el rol pedido es del otro lado de la cuenta (cliente o
	// interno). Ninguna cuenta cruza entre `cliente` y un rol interno, en
	// ninguna dirección; un rol tampoco puede quedar en un tenant del otro tipo
	// (DEC-141).
	ErrCruceAudiencia = stderrors.New("el rol no corresponde al lado de la cuenta (cliente o interno)")

	// ErrAutoescalamiento: un sujeto que no es administrador intentó modificar
	// su propio rol. Se rechaza antes de tocar el IdP (Requisito 9.2,
	// E4-HU-018 Escenario 9).
	ErrAutoescalamiento = stderrors.New("un sujeto no puede modificar su propio rol")

	// ErrNoAutorizado: el invocante no tiene el rol administrador para ejecutar
	// o consultar una operación de gobierno (Requisito 9.1, 10.3).
	ErrNoAutorizado = stderrors.New("operación de gobierno restringida a administrador")

	// ErrRevocadorNoCableado: el módulo no cableó el revocador de sesiones, así
	// que no puede cortar la sesión viva. Es un fallo de composición: se
	// responde 503 en vez de desactivar sin cortar (G-6).
	ErrRevocadorNoCableado = stderrors.New("gobierno: el revocador de sesiones no está cableado")

	// ErrIdpAdminNoCableado: el módulo no recibió IDPAdmin (p. ej. core antes
	// de cablear la cuenta de servicio de Keycloak), así que las operaciones
	// que tocan el IdP no están disponibles. Se rechazan antes de escribir.
	ErrIdpAdminNoCableado = stderrors.New("gobierno: la administración del IdP no está cableada")

	// ErrTenantInterno: se intentó crear con el id del tenant interno de AI27 o
	// desactivarlo. El tenant interno no se pisa ni se desactiva (DEC-144).
	ErrTenantInterno = stderrors.New("el tenant interno no se crea ni se desactiva por esta vía")

	// ErrTenantNoEncontrado: el tenant pedido no existe.
	ErrTenantNoEncontrado = stderrors.New("tenant no encontrado")

	// ErrAutoescalamientoAlcance: el actor intentó fijar su propio alcance.
	ErrAutoescalamientoAlcance = stderrors.New("un sujeto no puede modificar su propio alcance")

	// ErrRolSinAlcance: el sujeto no tiene el rol activo que admite ese
	// alcance: unidades solo para `monitorista`, subordinados solo para
	// `supervisor` y `coordinador` (DEC-140).
	ErrRolSinAlcance = stderrors.New("el rol activo del sujeto no admite ese alcance")

	// ErrSubordinadoRolInvalido: un subordinado pedido no tiene el rol que
	// corresponde: `monitorista` bajo un Supervisor, `supervisor` bajo un
	// Coordinador (DEC-140 #2).
	ErrSubordinadoRolInvalido = stderrors.New("un subordinado no tiene el rol que corresponde a su superior")

	// ErrSubordinadoConSuperior: un subordinado pedido ya está bajo otro
	// superior. La jerarquía es exclusiva; para moverlo, primero se quita del
	// otro (DEC-145 #2). También lo devuelve el repo cuando la unicidad de la
	// tabla resuelve una asignación concurrente.
	ErrSubordinadoConSuperior = stderrors.New("un subordinado ya tiene otro superior")

	// ErrIdpSyncPending: el IdP no quedó como dice la base local. Casi siempre
	// el cambio ya se comprometió en local (estado + traza + outbox) y la
	// sincronización falló tras los reintentos; el cambio local NO se revierte
	// (C1, DEC-085): local manda. En la resincronización del mismo rol
	// (DEC-192 #2) no hubo cambio local: el IdP sigue desalineado y el remedio
	// es el mismo, reintentar. El mensaje público no afirma ninguno de los dos.
	ErrIdpSyncPending = stderrors.New("sincronización con el IdP pendiente")
)

// clase asocia un centinela con su categoría de plataforma y su `codigo` de
// máquina. Un `codigo` vacío deja el genérico de la categoría (CodigoDe).
type clase struct {
	centinela error
	categoria platformerrors.Category
	codigo    string
}

// clases es la única tabla centinela → (status, codigo) del gobierno. La usan
// el handler HTTP y la fachada en proceso, así que los dos responden igual.
var clases = []clase{
	{ErrNoAutorizado, platformerrors.CategoryProhibido, ""},
	{ErrAutoescalamiento, platformerrors.CategoryProhibido, "autoescalamiento"},
	{ErrCruceAudiencia, platformerrors.CategoryConflicto, "rol_cruza_audiencia"},
	{ErrUltimoAdministrador, platformerrors.CategoryConflicto, "ultimo_administrador"},
	{ErrSujetoDesactivado, platformerrors.CategoryConflicto, "sujeto_desactivado"},
	{ErrSujetoYaTieneRol, platformerrors.CategoryConflicto, ""},
	{autorizacion.ErrAsignacionDuplicada, platformerrors.CategoryConflicto, ""},
	{autorizacion.ErrSujetoNoEncontrado, platformerrors.CategoryNoEncontrado, ""},
	{autorizacion.ErrRolFueraDeCatalogo, platformerrors.CategoryValidacion, ""},
	{ErrRevocadorNoCableado, platformerrors.CategoryDegradado, ""},
	{ErrIdpAdminNoCableado, platformerrors.CategoryDegradado, ""},
	{ErrTenantInterno, platformerrors.CategoryConflicto, ""},
	{ErrTenantNoEncontrado, platformerrors.CategoryNoEncontrado, ""},
	{ErrAutoescalamientoAlcance, platformerrors.CategoryProhibido, "autoescalamiento"},
	{ErrRolSinAlcance, platformerrors.CategoryConflicto, "rol_sin_alcance"},
	{ErrSubordinadoRolInvalido, platformerrors.CategoryConflicto, "subordinado_rol_invalido"},
	{ErrSubordinadoConSuperior, platformerrors.CategoryConflicto, "subordinado_con_superior"},
	// El cambio local sí ocurrió; el 409 avisa que falta sincronizar el IdP.
	// Va ANTES de las causas del IdP porque la primera fila que casa decide:
	// después de guardar, un `sub` que no está en el IdP también es 409
	// `idp_sync_pending`, no 404 (enmienda de DEC-192 #1).
	{ErrIdpSyncPending, platformerrors.CategoryConflicto, "idp_sync_pending"},
	// Condiciones PERMANENTES del IdP cuando todavía no se guardó nada
	// (DEC-192 #1): el alta con un usuario ajeno es 409 y un `sub` que no está
	// en el IdP al reactivar es 404. El `codigo` es el genérico de la categoría
	// (`conflicto`, `no_encontrado`), que el contrato ya admite.
	{idp.ErrConflicto, platformerrors.CategoryConflicto, ""},
	{idp.ErrUsuarioNoEncontrado, platformerrors.CategoryNoEncontrado, ""},
	// El IdP no responde en una operación que lo llama ANTES de cambiar algo en
	// la base (alta, reactivación): 503 degradado, no 501 "no implementado".
	// Como las dos de arriba, va después de ErrIdpSyncPending, que la envuelve
	// cuando el cambio local ya ocurrió.
	{idp.ErrProveedorNoDisponible, platformerrors.CategoryDegradado, ""},
}

// Classify traduce un error del gobierno a un *PlatformError con su categoría y
// su `codigo`, conservando la cadena (errors.Is sigue viendo el centinela). Un
// error que ya es de plataforma, o que no es de gobierno, se devuelve igual. El
// mensaje público es el del centinela, no la cadena envuelta.
func Classify(err error) error {
	if err == nil {
		return nil
	}
	// Un error que ya es de plataforma trae su categoría y su mensaje (p. ej. el
	// 503 de la revocación en el IdP): reclasificarlo por la causa envuelta le
	// quitaría el mensaje.
	var pe *platformerrors.PlatformError
	if stderrors.As(err, &pe) {
		return err
	}
	for _, c := range clases {
		if stderrors.Is(err, c.centinela) {
			return &platformerrors.PlatformError{
				Category: c.categoria,
				Message:  c.centinela.Error(),
				Err:      err,
				Codigo:   c.codigo,
			}
		}
	}
	return err
}
