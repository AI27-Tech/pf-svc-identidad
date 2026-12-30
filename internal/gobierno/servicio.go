// servicio.go implementa gobierno.Gobierno y gobierno.Consulta (E4-T6). Sigue
// el patrón transaccional de internal/sesion/servicio.go: una sola transacción
// de Postgres compromete estado + traza + outbox (atomicidad, Requisito 6), y
// la sincronización con el IdP ocurre DESPUÉS del commit, de forma reintentable
// (local manda, DEC-085 / C1). Un fallo del IdP no revierte el commit local.
package gobierno

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AI27-Tech/pf-pkg-contracts/packages/api-client-go/roles"
	platformerrors "github.com/AI27-Tech/pf-pkg-platform-go/errors"
	"github.com/AI27-Tech/pf-pkg-platform-go/outbox"

	"github.com/AI27-Tech/pf-svc-identidad/internal/autorizacion"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
	"github.com/AI27-Tech/pf-svc-identidad/internal/sesion"
)

// BeginTx abre una transacción de Postgres. Interfaz en el consumidor, igual
// que la de internal/sesion; la cumple *pgxpool.Pool. El caso de uso controla
// el commit (patrón Unit of Work).
type BeginTx interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// SujetoRepoTx es la parte de autorizacion.SujetoRepo que el gobierno usa,
// incluyendo las operaciones transaccionales que E4-T6 añadió.
type SujetoRepoTx interface {
	Crear(ctx context.Context, tx pgx.Tx, s autorizacion.Sujeto) (autorizacion.Sujeto, error)
	PorID(ctx context.Context, id string) (autorizacion.Sujeto, bool, error)
	PorIdpSubject(ctx context.Context, idpSubject string) (autorizacion.Sujeto, bool, error)
	FijarActivo(ctx context.Context, tx pgx.Tx, id string, activo bool) error
	Listar(ctx context.Context, f autorizacion.FiltroSujetos, cursor string) ([]autorizacion.SujetoListado, *string, error)
	FijarNombre(ctx context.Context, tx pgx.Tx, id, nombre string) error
}

// AsignacionRepoTx es la parte de autorizacion.AsignacionRolRepo que el
// gobierno usa.
type AsignacionRepoTx interface {
	ActivasDe(ctx context.Context, sujetoID string) ([]autorizacion.AsignacionRol, error)
	AsignarInicial(ctx context.Context, tx pgx.Tx, a autorizacion.AsignacionRol) error
	Reemplazar(ctx context.Context, tx pgx.Tx, in autorizacion.Reemplazo) error
	// ContarActivosConRol cuenta los sujetos con una asignación activa de un
	// rol dado. Lo usa la guarda del "último administrador" (G-7).
	ContarActivosConRol(ctx context.Context, rol autorizacion.Rol) (int, error)
	// UltimoRevocadoDe da el rol revocado más reciente del sujeto. Lo usa la
	// resincronización del mismo rol para quitar el grupo viejo (DEC-192 #2).
	UltimoRevocadoDe(ctx context.Context, sujetoID string) (autorizacion.Rol, bool, error)
}

// TrazaRepoTx escribe la traza dentro de la transacción del cambio.
type TrazaRepoTx interface {
	Registrar(ctx context.Context, tx pgx.Tx, c CambioAdministrativo) error
	Historial(ctx context.Context, sujetoID, cursor string) (PaginaHistorial, error)
}

// RevocadorSesion revoca las sesiones de un sujeto: al desactivarlo (G-6) y en
// la revocación administrativa (B-5). Lo cumple el servicio de sesión. El Paso
// 1 corre en la tx del gobierno, así la desactivación y el corte de la sesión
// se comprometen juntos (K-6); el Paso 2 (caché + IdP) va después del commit.
type RevocadorSesion interface {
	// RevocarSesionesDeSujetoEnTx revoca en `tx` las sesiones sin revocar del
	// sujeto, con su `sesion.revocada` y su auditoría (actor y motivo).
	RevocarSesionesDeSujetoEnTx(ctx context.Context, tx pgx.Tx, sujetoID, actorID, motivo string) ([]sesion.Paso1Result, error)
	// CerrarRevocadas cierra en el IdP, tras el commit, las sesiones revocadas.
	CerrarRevocadas(ctx context.Context, revocadas []sesion.Paso1Result) error
}

// nombres canónicos de los Hechos_Gobierno (G-2, C5). El tipo de la traza usa
// el mismo nombre (K-1).
const (
	hechoSujetoCreado      = "sujeto.creado"
	hechoSujetoDesactivado = "sujeto.desactivado"
	hechoSujetoReactivado  = "sujeto.reactivado"
	hechoRolAsignado       = "rol.asignado"
	hechoRolRevocado       = "rol.revocado"
	hechoAlcanceCambiado   = "alcance.cambiado"
)

// maxIntentosIdp es el máximo de intentos de la sincronización con el IdP tras
// el commit local (C1; patrón de DEC-088 A-7).
const maxIntentosIdp = 3

// servicio implementa Gobierno y Consulta. No se exporta: la raíz del módulo lo
// obtiene por NewServicio.
type servicio struct {
	tx         BeginTx
	publisher  *outbox.Publisher
	idpAdmin   idp.IdpAdmin
	sujetos    SujetoRepoTx
	asignacion AsignacionRepoTx
	traza      TrazaRepoTx
	revocador  RevocadorSesion
	alcance    AlcanceRepoTx

	// reintentoEspera permite inyectar la espera entre intentos en pruebas; por
	// omisión es una espera creciente real.
	reintentoEspera func(intento int)
}

var (
	_ Gobierno = (*servicio)(nil)
	_ Consulta = (*servicio)(nil)
)

// NewServicio construye el servicio de gobierno con sus colaboradores. El
// idpAdmin puede ser el doble en memoria (pruebas y desarrollo) o el adaptador
// real de Keycloak (tarea 11); ambos cumplen el mismo puerto.
func NewServicio(
	tx BeginTx,
	pub *outbox.Publisher,
	idpAdmin idp.IdpAdmin,
	sujetos SujetoRepoTx,
	asignacion AsignacionRepoTx,
	traza TrazaRepoTx,
	revocador RevocadorSesion,
	alcance AlcanceRepoTx,
) *servicio {
	return &servicio{
		tx:              tx,
		publisher:       pub,
		idpAdmin:        idpAdmin,
		sujetos:         sujetos,
		asignacion:      asignacion,
		traza:           traza,
		revocador:       revocador,
		alcance:         alcance,
		reintentoEspera: esperaCreciente,
	}
}

// AltaSujeto: Otorgamiento (IdP primero, G-3). Crea el usuario en el IdP, y en
// una sola transacción local crea el sujeto, su asignación inicial, dos filas
// de traza (sujeto.creado + rol.asignado) y dos hechos en outbox (G-8).
func (s *servicio) AltaSujeto(ctx context.Context, in AltaSujeto) (autorizacion.Sujeto, error) {
	if err := guardarAdministrador(in.ActorEsAdmin); err != nil {
		return autorizacion.Sujeto{}, fmt.Errorf("alta: %w", err)
	}
	if err := s.guardarIdpAdmin(); err != nil {
		return autorizacion.Sujeto{}, fmt.Errorf("alta: %w", err)
	}
	if !roles.EsRol(string(in.Rol)) {
		return autorizacion.Sujeto{}, fmt.Errorf("alta: %w", autorizacion.ErrRolFueraDeCatalogo)
	}
	if err := s.guardarLadoDelTenant(ctx, in.TenantID, in.Rol); err != nil {
		return autorizacion.Sujeto{}, fmt.Errorf("alta: %w", err)
	}
	// Paso 1 (Otorgamiento): crear el usuario en el IdP y obtener su sub opaco.
	sub, err := s.idpAdmin.CrearUsuario(ctx, idp.NuevoUsuario{
		Usuario:  in.IdentificadorUsuario,
		Nombre:   in.Nombre,
		TenantID: in.TenantID,
		Rol:      string(in.Rol),
	})
	if err != nil {
		return autorizacion.Sujeto{}, fmt.Errorf("alta: crear usuario en IdP: %w", err)
	}

	// Paso 2: estado local + traza + outbox en una sola transacción.
	var creado autorizacion.Sujeto
	err = s.enTx(ctx, func(tx pgx.Tx) error {
		var e error
		creado, e = s.sujetos.Crear(ctx, tx, autorizacion.Sujeto{
			ID:                   "", // lo genera la BD (gen_random_uuid)
			IdpSubject:           sub,
			TenantID:             in.TenantID,
			Activo:               true,
			Nombre:               in.Nombre,
			IdentificadorUsuario: in.IdentificadorUsuario,
		})
		if e != nil {
			return fmt.Errorf("crear sujeto: %w", e)
		}
		if e := s.asignacion.AsignarInicial(ctx, tx, autorizacion.AsignacionRol{
			SujetoID:    creado.ID,
			Rol:         in.Rol,
			TenantID:    in.TenantID,
			AsignadoPor: in.ActorID,
		}); e != nil {
			return traducirAsignacion(e)
		}
		if e := s.registrar(ctx, tx, hechoSujetoCreado, creado.ID, in.TenantID, in.ActorID); e != nil {
			return e
		}
		if e := s.registrar(ctx, tx, hechoRolAsignado, creado.ID, in.TenantID, in.ActorID); e != nil {
			return e
		}
		ahora := time.Now().UTC()
		if e := s.publicar(ctx, tx, hechoSujetoCreado, creado.ID, sub, in.TenantID, string(in.Rol), ahora); e != nil {
			return e
		}
		return s.publicar(ctx, tx, hechoRolAsignado, creado.ID, sub, in.TenantID, string(in.Rol), ahora)
	})
	if err != nil {
		return autorizacion.Sujeto{}, fmt.Errorf("alta: %w", err)
	}
	return creado, nil
}

// DesactivarSujeto: Retiro de acceso (local primero, G-3). En UNA tx marca
// inactivo, escribe traza y outbox y revoca las sesiones vivas del sujeto con
// su `sesion.revocada` (G-6, K-6): si el corte falla, nada se compromete y el
// sujeto sigue activo. Tras el commit cierra las sesiones en el IdP y
// deshabilita al usuario, reintentable.
//
// Idempotente: sobre un sujeto ya inactivo no repite traza ni outbox, pero
// vuelve a cortar (revoca una sesión que hubiera quedado viva, la cierra en el
// IdP y deshabilita), así un reintento completa un corte que falló a medias.
func (s *servicio) DesactivarSujeto(ctx context.Context, in CambioEstado) error {
	if err := guardarAdministrador(in.ActorEsAdmin); err != nil {
		return fmt.Errorf("desactivar: %w", err)
	}
	if err := s.guardarIdpAdmin(); err != nil {
		return fmt.Errorf("desactivar: %w", err)
	}
	if s.revocador == nil {
		return fmt.Errorf("desactivar: %w", ErrRevocadorNoCableado)
	}
	// Un administrador puede desactivarse, salvo que sea el último activo (G-7).
	if err := guardarUltimoAdministrador(ctx, s.asignacion, in.SujetoID); err != nil {
		return fmt.Errorf("desactivar: %w", err)
	}
	suj, ok, err := s.sujetos.PorID(ctx, in.SujetoID)
	if err != nil {
		return fmt.Errorf("desactivar: %w", err)
	}
	if !ok {
		return fmt.Errorf("desactivar: %w", autorizacion.ErrSujetoNoEncontrado)
	}

	var revocadas []sesion.Paso1Result
	err = s.enTx(ctx, func(tx pgx.Tx) error {
		if suj.Activo {
			if e := s.sujetos.FijarActivo(ctx, tx, in.SujetoID, false); e != nil {
				return e
			}
			if e := s.registrar(ctx, tx, hechoSujetoDesactivado, in.SujetoID, suj.TenantID, in.ActorID); e != nil {
				return e
			}
			if e := s.publicar(ctx, tx, hechoSujetoDesactivado, in.SujetoID, suj.IdpSubject, suj.TenantID, "", time.Now().UTC()); e != nil {
				return e
			}
		}
		var e error
		revocadas, e = s.revocador.RevocarSesionesDeSujetoEnTx(ctx, tx, in.SujetoID, in.ActorID, "")
		return e
	})
	if err != nil {
		return fmt.Errorf("desactivar: %w", err)
	}

	// Local ya mandó: el sujeto está inactivo y sus sesiones revocadas en AI27.
	// El cierre en el IdP y la deshabilitación se intentan los dos aunque uno
	// falle; un error aquí pide reintentar, que es idempotente.
	cierre := s.revocador.CerrarRevocadas(ctx, revocadas)
	deshabilitar := s.sincronizarIdp(ctx, func() error {
		return s.idpAdmin.DeshabilitarUsuario(ctx, suj.IdpSubject)
	})
	if err := errors.Join(cierre, deshabilitar); err != nil {
		return fmt.Errorf("desactivar: %w", err)
	}
	return nil
}

// ReactivarSujeto: Otorgamiento (IdP primero). Habilita en el IdP, luego marca
// activo, traza y outbox (sujeto.reactivado, C5).
func (s *servicio) ReactivarSujeto(ctx context.Context, in CambioEstado) error {
	if err := guardarAdministrador(in.ActorEsAdmin); err != nil {
		return fmt.Errorf("reactivar: %w", err)
	}
	if err := s.guardarIdpAdmin(); err != nil {
		return fmt.Errorf("reactivar: %w", err)
	}
	suj, ok, err := s.sujetos.PorID(ctx, in.SujetoID)
	if err != nil {
		return fmt.Errorf("reactivar: %w", err)
	}
	if !ok {
		return fmt.Errorf("reactivar: %w", autorizacion.ErrSujetoNoEncontrado)
	}
	if err := s.idpAdmin.HabilitarUsuario(ctx, suj.IdpSubject); err != nil {
		return fmt.Errorf("reactivar: habilitar en IdP: %w", err)
	}
	err = s.enTx(ctx, func(tx pgx.Tx) error {
		if e := s.sujetos.FijarActivo(ctx, tx, in.SujetoID, true); e != nil {
			return e
		}
		if e := s.registrar(ctx, tx, hechoSujetoReactivado, in.SujetoID, suj.TenantID, in.ActorID); e != nil {
			return e
		}
		return s.publicar(ctx, tx, hechoSujetoReactivado, in.SujetoID, suj.IdpSubject, suj.TenantID, "", time.Now().UTC())
	})
	if err != nil {
		return fmt.Errorf("reactivar: %w", err)
	}
	return nil
}

// ReemplazarRol: todo local en una tx (C1), luego sincroniza el IdP moviendo de
// grupo (quita el anterior antes de agregar el nuevo, 7.6). En la misma tx
// retira el alcance del rol anterior y lo deja en el detalle de la traza
// `rol.revocado` (DEC-140 #3). Pedir el rol que el sujeto ya tiene no es un
// rechazo: resincroniza su grupo en el IdP y responde éxito (DEC-192 #2).
func (s *servicio) ReemplazarRol(ctx context.Context, in ReemplazoRol) error {
	// Autoescalamiento antes que la guarda de administrador: un no-admin que
	// toca su propio rol recibe su código propio (E4-HU-018 Escenario 9).
	if err := guardarAutoescalamientoRol(in.ActorID, in.SujetoID, in.ActorEsAdmin); err != nil {
		return fmt.Errorf("reemplazar: %w", err)
	}
	if err := guardarAdministrador(in.ActorEsAdmin); err != nil {
		return fmt.Errorf("reemplazar: %w", err)
	}
	if err := s.guardarIdpAdmin(); err != nil {
		return fmt.Errorf("reemplazar: %w", err)
	}
	// Si el objetivo es administrador y cambia su rol a otro, no puede ser el
	// último administrador activo (G-7).
	if in.RolNuevo != autorizacion.RolAdministrador {
		if err := guardarUltimoAdministrador(ctx, s.asignacion, in.SujetoID); err != nil {
			return fmt.Errorf("reemplazar: %w", err)
		}
	}
	if !roles.EsRol(string(in.RolNuevo)) {
		return fmt.Errorf("reemplazar: %w", autorizacion.ErrRolFueraDeCatalogo)
	}
	suj, ok, err := s.sujetos.PorID(ctx, in.SujetoID)
	if err != nil {
		return fmt.Errorf("reemplazar: %w", err)
	}
	if !ok {
		return fmt.Errorf("reemplazar: %w", autorizacion.ErrSujetoNoEncontrado)
	}
	if !suj.Activo {
		return fmt.Errorf("reemplazar: %w", ErrSujetoDesactivado)
	}

	activas, err := s.asignacion.ActivasDe(ctx, in.SujetoID)
	if err != nil {
		return fmt.Errorf("reemplazar: %w", err)
	}
	if len(activas) == 0 {
		return fmt.Errorf("reemplazar: %w", ErrSujetoSinRol)
	}
	rolAnterior := activas[0].Rol
	if rolAnterior == in.RolNuevo {
		// Pedir el mismo rol RESINCRONIZA el grupo en el IdP en vez de
		// rechazarse (DEC-192 #2). Un cambio anterior que falló a medias deja al
		// usuario sin grupo (Cognito quitó y no agregó) o en el grupo viejo
		// (rollback de Keycloak, o Cognito no pudo quitar). Por eso se quita el
		// grupo del último rol revocado y se agrega el actual: así no queda en
		// dos grupos de rol (DEC-084). Es idempotente porque quitar un grupo que
		// el usuario no tiene es éxito en los dos IdP (Keycloak trata el 404 como
		// éxito; Cognito responde 200, medido en el PR #59). No se escribe traza
		// ni outbox: el estado local no cambió.
		//
		// shortcut: solo quita el ÚLTIMO rol revocado; un grupo de un rol más
		// viejo que el IdP conservara se queda. Subir a leer los grupos del IdP
		// si aparece un caso real.
		ultimo, ok, err := s.asignacion.UltimoRevocadoDe(ctx, in.SujetoID)
		if err != nil {
			return fmt.Errorf("reemplazar: %w", err)
		}
		anterior := ""
		if ok {
			anterior = string(ultimo)
		}
		// Sin traza, pero sí registro de quién cambió el acceso en el IdP. Solo
		// ids y roles, nunca nombre ni correo.
		slog.InfoContext(ctx, "gobierno: resincroniza el grupo de rol en el IdP",
			"actor_id", in.ActorID, "sujeto_id", in.SujetoID, "rol", string(in.RolNuevo), "rol_quitado", anterior)
		return s.sincronizarIdp(ctx, func() error {
			return s.idpAdmin.MoverDeGrupo(ctx, suj.IdpSubject, anterior, string(in.RolNuevo))
		})
	}
	if rolAnterior.EsInterno() != in.RolNuevo.EsInterno() {
		return fmt.Errorf("reemplazar: %w", ErrCruceAudiencia)
	}

	err = s.enTx(ctx, func(tx pgx.Tx) error {
		if e := s.asignacion.Reemplazar(ctx, tx, autorizacion.Reemplazo{
			SujetoID: in.SujetoID,
			RolNuevo: in.RolNuevo,
			ActorID:  in.ActorID,
		}); e != nil {
			return e
		}
		// El retiro va DESPUÉS del UPDATE de la asignación: si una fijación de
		// alcance concurrente tenía bloqueada la fila, este DELETE ya ve lo que
		// comprometió (READ COMMITTED) y no deja alcance del rol anterior.
		retirado, e := s.retirarAlcance(ctx, tx, in.SujetoID)
		if e != nil {
			return e
		}
		if e := s.traza.Registrar(ctx, tx, CambioAdministrativo{
			Tipo: hechoRolRevocado, SujetoID: in.SujetoID, TenantID: suj.TenantID, ActorID: in.ActorID, Detalle: retirado,
		}); e != nil {
			return e
		}
		if e := s.registrar(ctx, tx, hechoRolAsignado, in.SujetoID, suj.TenantID, in.ActorID); e != nil {
			return e
		}
		ahora := time.Now().UTC()
		if e := s.publicar(ctx, tx, hechoRolRevocado, in.SujetoID, suj.IdpSubject, suj.TenantID, string(rolAnterior), ahora); e != nil {
			return e
		}
		return s.publicar(ctx, tx, hechoRolAsignado, in.SujetoID, suj.IdpSubject, suj.TenantID, string(in.RolNuevo), ahora)
	})
	if err != nil {
		return fmt.Errorf("reemplazar: %w", err)
	}

	// Sincronizar el IdP: quitar el grupo anterior ANTES de agregar el nuevo (7.6).
	return s.sincronizarIdp(ctx, func() error {
		return s.idpAdmin.MoverDeGrupo(ctx, suj.IdpSubject, string(rolAnterior), string(in.RolNuevo))
	})
}

// FijarRol es fijarRolSujeto (C2): reemplaza el rol activo y, si el sujeto no
// tiene uno, se lo asigna. Vive aquí para que HTTP y la fachada no repitan la
// regla.
func (s *servicio) FijarRol(ctx context.Context, in ReemplazoRol) error {
	err := s.ReemplazarRol(ctx, in)
	if errors.Is(err, ErrSujetoSinRol) {
		err = s.AsignarRolInicial(ctx, AsignacionInicial{
			SujetoID: in.SujetoID, Rol: in.RolNuevo, ActorID: in.ActorID, ActorEsAdmin: in.ActorEsAdmin,
		})
	}
	return err
}

// AsignarRolInicial asigna un rol a un sujeto sin rol activo.
func (s *servicio) AsignarRolInicial(ctx context.Context, in AsignacionInicial) error {
	// Autoescalamiento antes que la guarda de administrador: un no-admin que
	// toca su propio rol recibe su código propio (E4-HU-018 Escenario 9).
	if err := guardarAutoescalamientoRol(in.ActorID, in.SujetoID, in.ActorEsAdmin); err != nil {
		return fmt.Errorf("asignar inicial: %w", err)
	}
	if err := guardarAdministrador(in.ActorEsAdmin); err != nil {
		return fmt.Errorf("asignar inicial: %w", err)
	}
	if !roles.EsRol(string(in.Rol)) {
		return fmt.Errorf("asignar inicial: %w", autorizacion.ErrRolFueraDeCatalogo)
	}
	suj, ok, err := s.sujetos.PorID(ctx, in.SujetoID)
	if err != nil {
		return fmt.Errorf("asignar inicial: %w", err)
	}
	if !ok {
		return fmt.Errorf("asignar inicial: %w", autorizacion.ErrSujetoNoEncontrado)
	}
	if !suj.Activo {
		return fmt.Errorf("asignar inicial: %w", ErrSujetoDesactivado)
	}
	if err := s.guardarLadoDelTenant(ctx, suj.TenantID, in.Rol); err != nil {
		return fmt.Errorf("asignar inicial: %w", err)
	}

	err = s.enTx(ctx, func(tx pgx.Tx) error {
		if e := s.asignacion.AsignarInicial(ctx, tx, autorizacion.AsignacionRol{
			SujetoID:    in.SujetoID,
			Rol:         in.Rol,
			TenantID:    suj.TenantID,
			AsignadoPor: in.ActorID,
		}); e != nil {
			return traducirAsignacion(e)
		}
		if e := s.registrar(ctx, tx, hechoRolAsignado, in.SujetoID, suj.TenantID, in.ActorID); e != nil {
			return e
		}
		return s.publicar(ctx, tx, hechoRolAsignado, in.SujetoID, suj.IdpSubject, suj.TenantID, string(in.Rol), time.Now().UTC())
	})
	if err != nil {
		return fmt.Errorf("asignar inicial: %w", err)
	}
	return nil
}

// EditarSujeto: el nombre local manda (una tx); luego se sincroniza el IdP con
// reintento (C1). El contrato no publica un hecho ni un tipo de traza para la
// edición, así que no escribe outbox ni cambio_identidad.
func (s *servicio) EditarSujeto(ctx context.Context, in EdicionSujeto) (SujetoDetalle, error) {
	if err := guardarAdministrador(in.ActorEsAdmin); err != nil {
		return SujetoDetalle{}, fmt.Errorf("editar: %w", err)
	}
	if err := s.guardarIdpAdmin(); err != nil {
		return SujetoDetalle{}, fmt.Errorf("editar: %w", err)
	}
	if strings.TrimSpace(in.Nombre) == "" {
		return SujetoDetalle{}, platformerrors.NewValidacion("el nombre no puede ir vacío")
	}
	suj, ok, err := s.sujetos.PorID(ctx, in.SujetoID)
	if err != nil {
		return SujetoDetalle{}, fmt.Errorf("editar: %w", err)
	}
	if !ok {
		return SujetoDetalle{}, fmt.Errorf("editar: %w", autorizacion.ErrSujetoNoEncontrado)
	}
	if err := s.enTx(ctx, func(tx pgx.Tx) error {
		return s.sujetos.FijarNombre(ctx, tx, in.SujetoID, in.Nombre)
	}); err != nil {
		return SujetoDetalle{}, fmt.Errorf("editar: %w", err)
	}
	if err := s.sincronizarIdp(ctx, func() error {
		return s.idpAdmin.ActualizarNombre(ctx, suj.IdpSubject, in.Nombre)
	}); err != nil {
		return SujetoDetalle{}, fmt.Errorf("editar: %w", err)
	}
	return s.detalle(ctx, in.SujetoID)
}

// RevocarSesionesSujeto revoca las sesiones vivas del sujeto con motivo
// (E4-HU-020, B-5). El sujeto sigue activo. Devuelve cuántas sesiones vivas
// (sin expirar) se revocaron; con DEC-138 es 0 o 1.
func (s *servicio) RevocarSesionesSujeto(ctx context.Context, in RevocacionSesiones) (int, error) {
	if err := guardarAdministrador(in.ActorEsAdmin); err != nil {
		return 0, fmt.Errorf("revocar sesiones: %w", err)
	}
	if strings.TrimSpace(in.Motivo) == "" {
		return 0, platformerrors.NewValidacion("el motivo de la revocación es obligatorio")
	}
	if s.revocador == nil {
		return 0, ErrRevocadorNoCableado
	}
	if _, ok, err := s.sujetos.PorID(ctx, in.SujetoID); err != nil {
		return 0, fmt.Errorf("revocar sesiones: %w", err)
	} else if !ok {
		return 0, fmt.Errorf("revocar sesiones: %w", autorizacion.ErrSujetoNoEncontrado)
	}
	var revocadas []sesion.Paso1Result
	if err := s.enTx(ctx, func(tx pgx.Tx) error {
		var e error
		revocadas, e = s.revocador.RevocarSesionesDeSujetoEnTx(ctx, tx, in.SujetoID, in.ActorID, in.Motivo)
		return e
	}); err != nil {
		return 0, fmt.Errorf("revocar sesiones: %w", err)
	}
	if err := s.revocador.CerrarRevocadas(ctx, revocadas); err != nil {
		return 0, fmt.Errorf("revocar sesiones: %w", err)
	}
	return contarVivas(revocadas, time.Now()), nil
}

// contarVivas cuenta las revocadas que no habían expirado: una sesión expirada
// sin revocar también se marca (tombstone), pero no era una sesión viva.
func contarVivas(revocadas []sesion.Paso1Result, ahora time.Time) int {
	n := 0
	for _, r := range revocadas {
		if r.Kind == sesion.Paso1Revoked && r.Tombstone.ExpiraEn.After(ahora) {
			n++
		}
	}
	return n
}

// SujetoPorID devuelve el detalle de un sujeto y su rol activo. Solo lo lee un
// administrador (G-10).
func (s *servicio) SujetoPorID(ctx context.Context, in LecturaSujeto) (SujetoDetalle, error) {
	if err := guardarAdministrador(in.ActorEsAdmin); err != nil {
		return SujetoDetalle{}, fmt.Errorf("consultar sujeto: %w", err)
	}
	return s.detalle(ctx, in.SujetoID)
}

// detalle lee el sujeto y su rol activo, sin guarda de actor.
func (s *servicio) detalle(ctx context.Context, sujetoID string) (SujetoDetalle, error) {
	suj, ok, err := s.sujetos.PorID(ctx, sujetoID)
	if err != nil {
		return SujetoDetalle{}, fmt.Errorf("consultar sujeto: %w", err)
	}
	if !ok {
		return SujetoDetalle{}, autorizacion.ErrSujetoNoEncontrado
	}
	det := SujetoDetalle{Sujeto: suj}
	activas, err := s.asignacion.ActivasDe(ctx, sujetoID)
	if err != nil {
		return SujetoDetalle{}, fmt.Errorf("consultar sujeto: %w", err)
	}
	if len(activas) > 0 {
		det.RolActivo = activas[0].Rol
		det.TieneRol = true
	}
	return det, nil
}

// ListarSujetos lista sujetos con su rol activo. Lee el administrador; el
// jefe_operativo solo Monitoristas, para elegirlos en /roster (DEC-142 #2).
func (s *servicio) ListarSujetos(ctx context.Context, in ListadoSujetos) (PaginaSujetos, error) {
	puedeLeer := in.ActorRol == autorizacion.RolAdministrador ||
		(in.ActorRol == autorizacion.RolJefeOperativo && in.Filtro.Rol == autorizacion.RolMonitorista)
	if !puedeLeer {
		return PaginaSujetos{}, fmt.Errorf("listar sujetos: %w", ErrNoAutorizado)
	}
	if in.Filtro.Rol != "" && !roles.EsRol(string(in.Filtro.Rol)) {
		return PaginaSujetos{}, fmt.Errorf("listar sujetos: %w", autorizacion.ErrRolFueraDeCatalogo)
	}
	filas, cursor, err := s.sujetos.Listar(ctx, in.Filtro, in.Cursor)
	if err != nil {
		return PaginaSujetos{}, err
	}
	pagina := PaginaSujetos{Sujetos: make([]SujetoDetalle, 0, len(filas)), CursorSiguiente: cursor}
	for _, f := range filas {
		pagina.Sujetos = append(pagina.Sujetos, SujetoDetalle{Sujeto: f.Sujeto, RolActivo: f.Rol, TieneRol: f.Rol != ""})
	}
	return pagina, nil
}

// HistorialDe devuelve los cambios administrativos de un sujeto. Solo lo lee
// un administrador (G-10).
func (s *servicio) HistorialDe(ctx context.Context, in LecturaSujeto, cursor string) (PaginaHistorial, error) {
	if err := guardarAdministrador(in.ActorEsAdmin); err != nil {
		return PaginaHistorial{}, fmt.Errorf("historial: %w", err)
	}
	return s.traza.Historial(ctx, in.SujetoID, cursor)
}

// enTx abre una transacción, ejecuta fn y hace commit; si fn falla, revierte.
// Mismo patrón que revocarLocalConEvento de sesión.
// guardarLadoDelTenant rechaza un rol del otro lado del tenant: `cliente` solo
// en un tenant de tipo cliente y los roles internos solo en el interno
// (DEC-141). Un tenant inexistente es un error de validación.
func (s *servicio) guardarLadoDelTenant(ctx context.Context, tenantID string, rol autorizacion.Rol) error {
	var tipo string
	err := s.enTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT tipo FROM identidad.tenant WHERE id = $1`, tenantID).Scan(&tipo)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return platformerrors.NewValidacion("el tenant %s no existe", tenantID)
	}
	if err != nil {
		return fmt.Errorf("leer tipo de tenant: %w", err)
	}
	if (tipo == "cliente") != (!rol.EsInterno()) {
		return ErrCruceAudiencia
	}
	return nil
}

func (s *servicio) enTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.tx.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op tras commit
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// registrar escribe una fila de traza con el nombre canónico del hecho (K-1).
func (s *servicio) registrar(ctx context.Context, tx pgx.Tx, tipo, sujetoID, tenantID, actorID string) error {
	return s.traza.Registrar(ctx, tx, CambioAdministrativo{
		Tipo:     tipo,
		SujetoID: sujetoID,
		TenantID: tenantID,
		ActorID:  actorID,
	})
}

// publicar escribe un hecho en el outbox dentro de la tx, con el payload en la
// forma del contrato (tracer.11, G-2 / Requisito 8.1, 8.2). El rol es opcional:
// solo lo llevan sujeto.creado, rol.asignado y rol.revocado. El instante del
// hecho es común a los hechos de un mismo cambio (se pasa desde el flujo).
func (s *servicio) publicar(ctx context.Context, tx pgx.Tx, tipo, agregadoID, idpSubject, tenantID, rol string, ocurridoEn time.Time) error {
	payload, err := codificarHecho(tipo, datosHecho{
		sujetoID:   agregadoID,
		idpSubject: idpSubject,
		tenantID:   tenantID,
		rol:        rol,
		ocurridoEn: ocurridoEn,
	})
	if err != nil {
		return fmt.Errorf("codificar hecho: %w", err)
	}
	ev := outbox.Event{
		Tipo:         tipo,
		Version:      1,
		AgregadoID:   agregadoID,
		Sensibilidad: outbox.SensibilidadAmplia,
		Payload:      payload,
	}
	return s.publisher.Publish(ctx, tx, ev)
}

// publicarAlcance escribe `alcance.cambiado` del sujeto en el outbox de la tx,
// con el mismo sobre que los demás hechos de gobierno (agregado sujeto_id).
func (s *servicio) publicarAlcance(ctx context.Context, tx pgx.Tx, a AlcanceEfectivo) error {
	payload, err := codificarAlcance(a)
	if err != nil {
		return fmt.Errorf("codificar alcance: %w", err)
	}
	return s.publisher.Publish(ctx, tx, outbox.Event{
		Tipo:         hechoAlcanceCambiado,
		Version:      1,
		AgregadoID:   a.SujetoID,
		Sensibilidad: outbox.SensibilidadAmplia,
		Payload:      payload,
	})
}

// sincronizarIdp ejecuta la operación del IdP con reintento de espera creciente
// (máx 3). Si se agotan, devuelve ErrIdpSyncPending SIN revertir el commit
// local (C1): local manda. Solo se llama DESPUÉS de guardar en la base.
func (s *servicio) sincronizarIdp(ctx context.Context, op func() error) error {
	var ultimo error
	for intento := 0; intento < maxIntentosIdp; intento++ {
		if ultimo = op(); ultimo == nil {
			return nil
		}
		// Un `sub` que no está en el IdP no aparece al reintentar, pero el
		// cambio local ya se guardó: sale ErrIdpSyncPending (409) sin
		// reintento, no un 404 que diría que nada pasó (enmienda de DEC-192 #1).
		// La causa se conserva en la cadena; la tabla `clases` pone
		// ErrIdpSyncPending antes que ErrUsuarioNoEncontrado.
		if errors.Is(ultimo, idp.ErrUsuarioNoEncontrado) {
			return fmt.Errorf("%w: %w", ErrIdpSyncPending, ultimo)
		}
		// Un conflicto tampoco converge; se devuelve tal cual (DEC-192 #1).
		if errors.Is(ultimo, idp.ErrConflicto) {
			return ultimo
		}
		if intento < maxIntentosIdp-1 && s.reintentoEspera != nil {
			s.reintentoEspera(intento)
		}
	}
	return fmt.Errorf("%w: %w", ErrIdpSyncPending, ultimo)
}

// esperaCreciente duerme 1s, 2s, 4s… según el intento (patrón DEC-088 A-7).
func esperaCreciente(intento int) {
	time.Sleep(time.Duration(1<<intento) * time.Second)
}

// traducirAsignacion convierte el error de "ya existe asignación activa" del
// repo (ErrAsignacionActivaExiste) al centinela de dominio ErrSujetoYaTieneRol.
func traducirAsignacion(err error) error {
	if errors.Is(err, autorizacion.ErrAsignacionActivaExiste) {
		return ErrSujetoYaTieneRol
	}
	return err
}
