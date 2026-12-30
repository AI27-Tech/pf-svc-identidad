package gobierno_test

import (
	"context"
	"errors"
	"io/fs"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AI27-Tech/pf-pkg-platform-go/outbox"

	"github.com/AI27-Tech/pf-svc-identidad/internal/autorizacion"
	autzpg "github.com/AI27-Tech/pf-svc-identidad/internal/autorizacion/postgres"
	"github.com/AI27-Tech/pf-svc-identidad/internal/dbtest"
	"github.com/AI27-Tech/pf-svc-identidad/internal/gobierno"
	gobpg "github.com/AI27-Tech/pf-svc-identidad/internal/gobierno/postgres"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp/memory"
	"github.com/AI27-Tech/pf-svc-identidad/internal/sesion"
	"github.com/AI27-Tech/pf-svc-identidad/migrations"
)

// Este archivo cubre, contra Postgres real, las propiedades del SERVICIO de
// gobierno de E4-T6: atomicidad del cambio (Property 1/3, Tarea 7.6), "local
// manda tras un fallo del IdP" (Property 6, Tarea 7.7), autoescalamiento y
// último administrador (Property 7, Tarea 8.2) y el resolver de sujeto
// (Property 5, Tarea 9.2). Se saltan sin IDENTIDAD_TEST_DB.
//
// Caja negra (package gobierno_test): construye el servicio por NewServicio con
// los repos reales sobre un pool y el doble en memoria del IdP, y lo usa por
// sus interfaces Gobierno/Consulta.

const (
	esquema  = "identidad"
	rolBD    = "svc_identidad"
	tenantAI = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	admin1   = "11111111-1111-4111-8111-111111111111"
)

// --- 7.6: atomicidad del alta (Property 1 y 3) ------------------------------

func TestAltaAtomicaPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)

	t.Run("alta exitosa deja estado + 2 trazas + 2 eventos", func(t *testing.T) {
		prov := memory.New()
		svc := gobierno.NewServicio(pool, outbox.NewPublisher(), prov,
			autzpg.NewSujetoRepo(pool), autzpg.NewAsignacionRolRepo(pool), gobpg.NewTrazaRepo(pool), nil, gobpg.NewAlcanceRepo(pool))
		creado, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
			Nombre: "Ana", IdentificadorUsuario: "ana@ai27.mx",
			Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
			ActorID: admin1, ActorEsAdmin: true,
		})
		if err != nil {
			t.Fatalf("AltaSujeto: %v", err)
		}
		if creado.ID == "" {
			t.Fatal("el sujeto creado no trae id")
		}
		assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.sujeto WHERE id=$1`, creado.ID)
		assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id=$1 AND revocado_en IS NULL`, creado.ID)
		assertConteo(t, ctx, pool, 2, `SELECT count(*) FROM identidad.cambio_identidad WHERE sujeto_id=$1`, creado.ID)
		assertConteo(t, ctx, pool, 2, `SELECT count(*) FROM identidad.outbox WHERE agregado_id=$1`, creado.ID)
		if _, _, _, _, _, existe := prov.UsuarioAdmin(creado.IdpSubject); !existe {
			t.Error("el alta debería haber creado el usuario en el IdP")
		}
	})

	t.Run("fallo del Commit no deja estado", func(t *testing.T) {
		prov := memory.New()
		faulty := &faultyBegin{real: pool, punto: fallaCommit}
		svc := gobierno.NewServicio(faulty, outbox.NewPublisher(), prov,
			autzpg.NewSujetoRepo(pool), autzpg.NewAsignacionRolRepo(pool), gobpg.NewTrazaRepo(pool), nil, gobpg.NewAlcanceRepo(pool))

		_, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
			Nombre: "Beto", IdentificadorUsuario: "beto@ai27.mx",
			Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
			ActorID: admin1, ActorEsAdmin: true,
		})
		if err == nil {
			t.Fatal("se esperaba error al fallar el Commit")
		}
		// El IdP es idempotente por usuario: recuperamos el sub que generó para
		// beto y confirmamos que NO quedó sujeto local con ese sub.
		sub, _ := prov.CrearUsuario(ctx, idp.NuevoUsuario{Usuario: "beto@ai27.mx"})
		assertConteo(t, ctx, pool, 0, `SELECT count(*) FROM identidad.sujeto WHERE idp_subject=$1`, sub)
	})

	t.Run("fallo del Begin no deja estado", func(t *testing.T) {
		prov := memory.New()
		faulty := &faultyBegin{real: pool, punto: fallaBegin}
		svc := gobierno.NewServicio(faulty, outbox.NewPublisher(), prov,
			autzpg.NewSujetoRepo(pool), autzpg.NewAsignacionRolRepo(pool), gobpg.NewTrazaRepo(pool), nil, gobpg.NewAlcanceRepo(pool))

		antes := conteo(t, ctx, pool, `SELECT count(*) FROM identidad.sujeto`)
		_, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
			Nombre: "Caro", IdentificadorUsuario: "caro@ai27.mx",
			Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
			ActorID: admin1, ActorEsAdmin: true,
		})
		if err == nil {
			t.Fatal("se esperaba error al fallar el Begin")
		}
		if despues := conteo(t, ctx, pool, `SELECT count(*) FROM identidad.sujeto`); antes != despues {
			t.Errorf("el fallo del Begin dejó estado: sujetos antes=%d, después=%d", antes, despues)
		}
	})
}

// --- 7.6 (reemplazo): exactamente dos trazas y dos eventos ------------------

func TestReemplazarRolAtomicoPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)

	prov := memory.New()
	svc := nuevoServicioGob(pool, pool, prov)
	creado, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
		Nombre: "Dani", IdentificadorUsuario: "dani@ai27.mx",
		Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
		ActorID: admin1, ActorEsAdmin: true,
	})
	if err != nil {
		t.Fatalf("alta previa: %v", err)
	}

	if err := svc.ReemplazarRol(ctx, gobierno.ReemplazoRol{
		SujetoID: creado.ID, RolNuevo: autorizacion.RolSupervisor,
		ActorID: admin1, ActorEsAdmin: true,
	}); err != nil {
		t.Fatalf("ReemplazarRol: %v", err)
	}

	assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id=$1 AND revocado_en IS NULL`, creado.ID)
	assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id=$1 AND revocado_en IS NOT NULL`, creado.ID)
	assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.cambio_identidad WHERE sujeto_id=$1 AND tipo='rol.revocado'`, creado.ID)
	assertConteo(t, ctx, pool, 2, `SELECT count(*) FROM identidad.cambio_identidad WHERE sujeto_id=$1 AND tipo='rol.asignado'`, creado.ID)
	if _, _, _, grupo, _, _ := prov.UsuarioAdmin(creado.IdpSubject); grupo != string(autorizacion.RolSupervisor) {
		t.Errorf("grupo en el IdP = %q; esperaba supervisor", grupo)
	}
}

// --- 7.7: local manda tras un fallo del IdP (Property 6) --------------------

func TestLocalMandaTrasFalloIdpPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)

	prov := memory.New()
	svc := nuevoServicioGob(pool, pool, prov)
	creado, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
		Nombre: "Edu", IdentificadorUsuario: "edu@ai27.mx",
		Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
		ActorID: admin1, ActorEsAdmin: true,
	})
	if err != nil {
		t.Fatalf("alta previa: %v", err)
	}

	// Desactivar con el IdP caído: el corte local se compromete, el IdP falla.
	prov.SimularCaida(true)
	err = svc.DesactivarSujeto(ctx, gobierno.CambioEstado{
		SujetoID: creado.ID, ActorID: admin1, ActorEsAdmin: true,
	})
	if !errors.Is(err, gobierno.ErrIdpSyncPending) {
		t.Fatalf("esperaba ErrIdpSyncPending, obtuve: %v", err)
	}

	var activo bool
	if e := pool.QueryRow(ctx, `SELECT activo FROM identidad.sujeto WHERE id=$1`, creado.ID).Scan(&activo); e != nil {
		t.Fatalf("leer activo: %v", e)
	}
	if activo {
		t.Error("el sujeto debería estar inactivo pese al fallo del IdP (local manda)")
	}
	assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.cambio_identidad WHERE sujeto_id=$1 AND tipo='sujeto.desactivado'`, creado.ID)
	assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.outbox WHERE agregado_id=$1 AND tipo='sujeto.desactivado'`, creado.ID)
}

// --- 8.2: autoescalamiento y último administrador (Property 7) --------------

func TestAutoescalamientoYUltimoAdminPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)

	prov := memory.New()
	svc := nuevoServicioGob(pool, pool, prov)

	moni, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
		Nombre: "Moni", IdentificadorUsuario: "moni@ai27.mx",
		Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
		ActorID: admin1, ActorEsAdmin: true,
	})
	if err != nil {
		t.Fatalf("alta monitorista: %v", err)
	}

	// Autoescalamiento: moni (no admin) intenta cambiar su propio rol. Se
	// rechaza antes del IdP, sin escribir nada y con su centinela propio (403
	// `autoescalamiento`): la guarda corre antes que la de administrador.
	err = svc.ReemplazarRol(ctx, gobierno.ReemplazoRol{
		SujetoID: moni.ID, RolNuevo: autorizacion.RolAdministrador,
		ActorID: moni.ID, ActorEsAdmin: false,
	})
	if !errors.Is(err, gobierno.ErrAutoescalamiento) {
		t.Errorf("autoescalamiento: esperaba ErrAutoescalamiento, obtuve %v", err)
	}
	// Pedir el rol que ya tiene responde éxito y resincroniza el grupo en el
	// IdP (DEC-192 #2); antes era un 409 `rol_igual` que no llegaba al IdP.
	err = svc.ReemplazarRol(ctx, gobierno.ReemplazoRol{
		SujetoID: moni.ID, RolNuevo: autorizacion.RolMonitorista,
		ActorID: admin1, ActorEsAdmin: true,
	})
	if err != nil {
		t.Errorf("mismo rol: esperaba éxito (resincroniza), obtuve %v", err)
	}
	// Sin efecto en el estado local: moni sigue monitorista, no se escaló.
	assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id=$1 AND rol_codigo='monitorista' AND revocado_en IS NULL`, moni.ID)
	assertConteo(t, ctx, pool, 0, `SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id=$1 AND rol_codigo='administrador'`, moni.ID)

	// Último administrador: un solo admin en el sistema.
	adminSuj, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
		Nombre: "Admin", IdentificadorUsuario: "admin@ai27.mx",
		Rol: autorizacion.RolAdministrador, TenantID: tenantAI,
		ActorID: admin1, ActorEsAdmin: true,
	})
	if err != nil {
		t.Fatalf("alta admin: %v", err)
	}

	err = svc.ReemplazarRol(ctx, gobierno.ReemplazoRol{
		SujetoID: adminSuj.ID, RolNuevo: autorizacion.RolMonitorista,
		ActorID: adminSuj.ID, ActorEsAdmin: true,
	})
	if !errors.Is(err, gobierno.ErrUltimoAdministrador) {
		t.Errorf("último admin (reemplazo): esperaba ErrUltimoAdministrador, obtuve %v", err)
	}
	err = svc.DesactivarSujeto(ctx, gobierno.CambioEstado{
		SujetoID: adminSuj.ID, ActorID: adminSuj.ID, ActorEsAdmin: true,
	})
	if !errors.Is(err, gobierno.ErrUltimoAdministrador) {
		t.Errorf("último admin (desactivar): esperaba ErrUltimoAdministrador, obtuve %v", err)
	}
	assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id=$1 AND rol_codigo='administrador' AND revocado_en IS NULL`, adminSuj.ID)
	var adminActivo bool
	if e := pool.QueryRow(ctx, `SELECT activo FROM identidad.sujeto WHERE id=$1`, adminSuj.ID).Scan(&adminActivo); e != nil {
		t.Fatalf("leer activo del admin: %v", e)
	}
	if !adminActivo {
		t.Error("el último admin no debió desactivarse")
	}
}

// --- DEC-192 #2: reintentar el mismo rol resincroniza el grupo en el IdP -----

// TestMismoRolResincronizaGrupoPg: si un cambio de rol falló entre quitar el
// grupo viejo y poner el nuevo, el usuario quedó SIN grupo en el IdP y no puede
// entrar. Pedir otra vez el mismo rol lo deja en el grupo correcto y responde
// éxito, sin escribir traza ni outbox de un cambio que no ocurrió.
func TestMismoRolResincronizaGrupoPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)

	prov := memory.New()
	// Mismo cableado que nuevoServicioGob, con el espía como IdpAdmin.
	espia := &espiaGrupo{Provider: prov}
	svc := gobierno.NewServicio(pool, outbox.NewPublisher(), espia,
		autzpg.NewSujetoRepo(pool), autzpg.NewAsignacionRolRepo(pool), gobpg.NewTrazaRepo(pool), revocadorGob(pool, prov), gobpg.NewAlcanceRepo(pool))
	moni, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
		Nombre: "Moni", IdentificadorUsuario: "moni.resync@ai27.mx",
		Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
		ActorID: admin1, ActorEsAdmin: true,
	})
	if err != nil {
		t.Fatalf("alta previa: %v", err)
	}
	suj, _, err := autzpg.NewSujetoRepo(pool).PorID(ctx, moni.ID)
	if err != nil {
		t.Fatalf("leer sujeto: %v", err)
	}

	// El IdP quedó a medias: el usuario existe pero sin grupo de rol.
	prov.QuitarDeGrupo(suj.IdpSubject)
	if _, _, _, grupo, _, _ := prov.UsuarioAdmin(suj.IdpSubject); grupo != "" {
		t.Fatalf("preparación: el usuario debía quedar sin grupo, tiene %q", grupo)
	}

	trazasAntes := conteo(t, ctx, pool, `SELECT count(*) FROM identidad.cambio_identidad WHERE sujeto_id=$1`, moni.ID)
	eventosAntes := conteo(t, ctx, pool, `SELECT count(*) FROM identidad.outbox WHERE agregado_id=$1`, moni.ID)

	// Reintento del administrador con el MISMO rol.
	if err := svc.ReemplazarRol(ctx, gobierno.ReemplazoRol{
		SujetoID: moni.ID, RolNuevo: autorizacion.RolMonitorista,
		ActorID: admin1, ActorEsAdmin: true,
	}); err != nil {
		t.Fatalf("mismo rol: esperaba éxito, obtuve %v", err)
	}
	if _, _, _, grupo, _, _ := prov.UsuarioAdmin(suj.IdpSubject); grupo != string(autorizacion.RolMonitorista) {
		t.Errorf("grupo en el IdP = %q; se esperaba %q", grupo, autorizacion.RolMonitorista)
	}
	// Idempotente: repetirlo deja el mismo estado.
	if err := svc.ReemplazarRol(ctx, gobierno.ReemplazoRol{
		SujetoID: moni.ID, RolNuevo: autorizacion.RolMonitorista,
		ActorID: admin1, ActorEsAdmin: true,
	}); err != nil {
		t.Fatalf("segunda resincronización: %v", err)
	}
	if _, _, _, grupo, _, _ := prov.UsuarioAdmin(suj.IdpSubject); grupo != string(autorizacion.RolMonitorista) {
		t.Errorf("grupo tras repetir = %q; se esperaba %q", grupo, autorizacion.RolMonitorista)
	}

	// Sin rol revocado previo, la resincronización SOLO agrega: rolAnterior
	// vacío. Mandar el mismo rol como anterior haría un quitar+agregar que lo
	// deja sin grupo entre los dos pasos, justo la falla que DEC-192 #2 repara.
	if len(espia.movimientos) != 2 {
		t.Fatalf("movimientos en el IdP = %v; se esperaban 2 resincronizaciones", espia.movimientos)
	}
	for _, m := range espia.movimientos {
		if m.anterior != "" || m.nuevo != string(autorizacion.RolMonitorista) {
			t.Errorf("MoverDeGrupo(anterior=%q, nuevo=%q); se esperaba anterior vacío y nuevo monitorista", m.anterior, m.nuevo)
		}
	}

	// La asignación local no se duplicó ni cambió, y no hay traza ni evento de
	// un cambio que no ocurrió.
	assertConteo(t, ctx, pool, 1, `SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id=$1 AND rol_codigo='monitorista' AND revocado_en IS NULL`, moni.ID)
	assertConteo(t, ctx, pool, trazasAntes, `SELECT count(*) FROM identidad.cambio_identidad WHERE sujeto_id=$1`, moni.ID)
	assertConteo(t, ctx, pool, eventosAntes, `SELECT count(*) FROM identidad.outbox WHERE agregado_id=$1`, moni.ID)
}

// TestMismoRolQuitaElGrupoViejoPg: si el cambio de rol falló y el usuario se
// quedó en el grupo VIEJO (rollback de Keycloak, o Cognito no pudo quitar), el
// reintento del mismo rol tiene que quitar ese grupo, no solo agregar el nuevo.
// Si no, el usuario queda en dos grupos de rol (DEC-084).
func TestMismoRolQuitaElGrupoViejoPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)

	prov := memory.New()
	espia := &espiaGrupo{Provider: prov}
	svc := gobierno.NewServicio(pool, outbox.NewPublisher(), espia,
		autzpg.NewSujetoRepo(pool), autzpg.NewAsignacionRolRepo(pool), gobpg.NewTrazaRepo(pool), revocadorGob(pool, prov), gobpg.NewAlcanceRepo(pool))
	moni, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
		Nombre: "Moni", IdentificadorUsuario: "moni.viejo@ai27.mx",
		Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
		ActorID: admin1, ActorEsAdmin: true,
	})
	if err != nil {
		t.Fatalf("alta previa: %v", err)
	}
	suj, _, err := autzpg.NewSujetoRepo(pool).PorID(ctx, moni.ID)
	if err != nil {
		t.Fatalf("leer sujeto: %v", err)
	}

	// Cambio a supervisor con el IdP fallando: local manda y el IdP se queda
	// con el grupo viejo, como tras el rollback de Keycloak.
	prov.SimularCaida(true)
	err = svc.ReemplazarRol(ctx, gobierno.ReemplazoRol{
		SujetoID: moni.ID, RolNuevo: autorizacion.RolSupervisor,
		ActorID: admin1, ActorEsAdmin: true,
	})
	if !errors.Is(err, gobierno.ErrIdpSyncPending) {
		t.Fatalf("cambio con IdP caído: esperaba ErrIdpSyncPending, obtuve %v", err)
	}
	prov.SimularCaida(false)
	if _, _, _, grupo, _, _ := prov.UsuarioAdmin(suj.IdpSubject); grupo != string(autorizacion.RolMonitorista) {
		t.Fatalf("preparación: el usuario debía quedar en el grupo viejo, tiene %q", grupo)
	}

	// Reintento del administrador con el MISMO rol (supervisor).
	espia.movimientos = nil
	if err := svc.ReemplazarRol(ctx, gobierno.ReemplazoRol{
		SujetoID: moni.ID, RolNuevo: autorizacion.RolSupervisor,
		ActorID: admin1, ActorEsAdmin: true,
	}); err != nil {
		t.Fatalf("mismo rol: esperaba éxito, obtuve %v", err)
	}
	want := []movimientoGrupo{{string(autorizacion.RolMonitorista), string(autorizacion.RolSupervisor)}}
	if len(espia.movimientos) != 1 || espia.movimientos[0] != want[0] {
		t.Errorf("MoverDeGrupo = %v; se esperaba %v (quitar el último rol revocado)", espia.movimientos, want)
	}
}

// TestMismoRolRespetaLasGuardasPg: la resincronización cambia el acceso en el
// IdP, así que pasa por las mismas guardas que un cambio de rol. Un sujeto
// desactivado no recupera su grupo, y quien no es administrador no la dispara.
func TestMismoRolRespetaLasGuardasPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)

	prov := memory.New()
	espia := &espiaGrupo{Provider: prov}
	svc := gobierno.NewServicio(pool, outbox.NewPublisher(), espia,
		autzpg.NewSujetoRepo(pool), autzpg.NewAsignacionRolRepo(pool), gobpg.NewTrazaRepo(pool), revocadorGob(pool, prov), gobpg.NewAlcanceRepo(pool))
	alta := func(usuario string) string {
		t.Helper()
		s, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
			Nombre: "Moni", IdentificadorUsuario: usuario,
			Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
			ActorID: admin1, ActorEsAdmin: true,
		})
		if err != nil {
			t.Fatalf("alta %s: %v", usuario, err)
		}
		return s.ID
	}
	activo := alta("moni.guardas@ai27.mx")
	inactivo := alta("moni.inactivo@ai27.mx")
	if err := svc.DesactivarSujeto(ctx, gobierno.CambioEstado{SujetoID: inactivo, ActorID: admin1, ActorEsAdmin: true}); err != nil {
		t.Fatalf("desactivar: %v", err)
	}

	casos := []struct {
		nombre   string
		in       gobierno.ReemplazoRol
		esperado error
	}{
		{"sujeto desactivado", gobierno.ReemplazoRol{SujetoID: inactivo, ActorID: admin1, ActorEsAdmin: true}, gobierno.ErrSujetoDesactivado},
		{"actor no administrador", gobierno.ReemplazoRol{SujetoID: activo, ActorID: admin1, ActorEsAdmin: false}, gobierno.ErrNoAutorizado},
		{"no administrador sobre sí mismo", gobierno.ReemplazoRol{SujetoID: activo, ActorID: activo, ActorEsAdmin: false}, gobierno.ErrAutoescalamiento},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			espia.movimientos = nil
			c.in.RolNuevo = autorizacion.RolMonitorista // el rol que ya tiene
			if err := svc.ReemplazarRol(ctx, c.in); !errors.Is(err, c.esperado) {
				t.Errorf("esperaba %v, obtuve %v", c.esperado, err)
			}
			if len(espia.movimientos) != 0 {
				t.Errorf("MoverDeGrupo = %v; no debía llegar al IdP", espia.movimientos)
			}
		})
	}
}

// espiaGrupo anota los MoverDeGrupo que recibe el IdP, para comprobar CON QUÉ
// roles se llama (el doble en memoria ignora el rol anterior).
type espiaGrupo struct {
	*memory.Provider
	movimientos []movimientoGrupo
}

type movimientoGrupo struct{ anterior, nuevo string }

func (e *espiaGrupo) MoverDeGrupo(ctx context.Context, idpSubject, rolAnterior, rolNuevo string) error {
	e.movimientos = append(e.movimientos, movimientoGrupo{rolAnterior, rolNuevo})
	return e.Provider.MoverDeGrupo(ctx, idpSubject, rolAnterior, rolNuevo)
}

// --- 9.2: resolver de sujeto (Property 5) -----------------------------------

func TestResolverSujetoPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)

	prov := memory.New()
	svc := nuevoServicioGob(pool, pool, prov)
	creado, err := svc.AltaSujeto(ctx, gobierno.AltaSujeto{
		Nombre: "Fer", IdentificadorUsuario: "fer@ai27.mx",
		Rol: autorizacion.RolMonitorista, TenantID: tenantAI,
		ActorID: admin1, ActorEsAdmin: true,
	})
	if err != nil {
		t.Fatalf("alta previa: %v", err)
	}

	sujetos := autzpg.NewSujetoRepo(pool)
	// La costura subDeToken lee el sub del AccessToken (en prueba lo inyectamos ahí).
	resolver := gobierno.NewResolverSujeto(sujetos, func(tok idp.Token) (string, error) {
		return tok.AccessToken, nil
	})

	ref, err := resolver.ResolveSujeto(ctx, idp.Token{AccessToken: creado.IdpSubject})
	if err != nil {
		t.Fatalf("resolver sub activo: %v", err)
	}
	if ref.SujetoID != creado.ID || ref.TenantID != tenantAI {
		t.Errorf("SujetoRef = %+v; esperaba SujetoID=%s TenantID=%s", ref, creado.ID, tenantAI)
	}

	_, err = resolver.ResolveSujeto(ctx, idp.Token{AccessToken: "sub-que-no-existe"})
	if !errors.Is(err, sesion.ErrSujetoUnresolved) {
		t.Errorf("sub inexistente: esperaba ErrSujetoUnresolved, obtuve %v", err)
	}

	if e := svc.DesactivarSujeto(ctx, gobierno.CambioEstado{
		SujetoID: creado.ID, ActorID: admin1, ActorEsAdmin: true,
	}); e != nil {
		t.Fatalf("desactivar para la prueba del resolver: %v", e)
	}
	_, err = resolver.ResolveSujeto(ctx, idp.Token{AccessToken: creado.IdpSubject})
	if !errors.Is(err, sesion.ErrSujetoUnresolved) {
		t.Errorf("sujeto inactivo: esperaba ErrSujetoUnresolved, obtuve %v", err)
	}
}

// --- utilidades compartidas de este paquete ---------------------------------

// nuevoServicioGob construye el servicio con los repos reales sobre `pool`, el
// doble en memoria del IdP y `tx` como fuente de transacciones (el pool, o un
// faultyBegin). Devuelve la interfaz de escritura.
func nuevoServicioGob(tx gobierno.BeginTx, pool *pgxpool.Pool, prov *memory.Provider) gobierno.Gobierno {
	return gobierno.NewServicio(tx, outbox.NewPublisher(), prov,
		autzpg.NewSujetoRepo(pool), autzpg.NewAsignacionRolRepo(pool), gobpg.NewTrazaRepo(pool), revocadorGob(pool, prov), gobpg.NewAlcanceRepo(pool))
}

// revocadorGob es el servicio de sesión real sobre `pool`, con su auditoría,
// como lo cablea identidad.New para el gobierno (G-6, B-5).
func revocadorGob(pool *pgxpool.Pool, prov *memory.Provider) gobierno.RevocadorSesion {
	return sesion.NewServicio(prov, pool, outbox.NewPublisher(), nil,
		sesion.WithAuditRecorder(sesion.NewAuditRecorder(nil)))
}

func prepararPoolGob(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()
	admin, closeAdmin := dbtest.AdminConn(t, ctx)
	t.Cleanup(closeAdmin)

	limpiar := func() {
		c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		dbtest.Exec(t, c, admin, "DROP SCHEMA IF EXISTS "+pgx.Identifier{esquema}.Sanitize()+" CASCADE")
		dbtest.Exec(t, c, admin, "DROP ROLE IF EXISTS "+pgx.Identifier{rolBD}.Sanitize())
	}
	limpiar()
	t.Cleanup(limpiar)

	files, err := fs.Glob(migrations.FS, esquema+"/*.sql")
	if err != nil {
		t.Fatalf("listar migraciones: %v", err)
	}
	sort.Strings(files)
	for _, f := range files {
		sqlBytes, err := migrations.FS.ReadFile(f)
		if err != nil {
			t.Fatalf("leer %s: %v", f, err)
		}
		if _, err := admin.Exec(ctx, string(sqlBytes)); err != nil {
			t.Fatalf("aplicar %s: %v", f, err)
		}
	}

	pool, closePool := dbtest.PoolAs(t, ctx, rolBD, esquema)
	t.Cleanup(closePool)
	return pool
}

func sembrarTenantGob(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx,
		`INSERT INTO identidad.tenant (id, nombre, tipo) VALUES ($1,'AI27','interno')`, tenantAI); err != nil {
		t.Fatalf("sembrar tenant: %v", err)
	}
}

func conteo(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("contar (%q): %v", sql, err)
	}
	return n
}

func assertConteo(t *testing.T, ctx context.Context, pool *pgxpool.Pool, esperado int, sql string, args ...any) {
	t.Helper()
	if got := conteo(t, ctx, pool, sql, args...); got != esperado {
		t.Errorf("conteo = %d; esperaba %d (%q)", got, esperado, sql)
	}
}

// --- faultyBegin: BeginTx que falla en Begin o en Commit --------------------

type puntoFalla int

const (
	fallaBegin puntoFalla = iota
	fallaCommit
)

type faultyBegin struct {
	real  *pgxpool.Pool
	punto puntoFalla
}

var errFallaInyectada = errors.New("gobierno_test: falla inyectada en la transacción")

func (f *faultyBegin) Begin(ctx context.Context) (pgx.Tx, error) {
	if f.punto == fallaBegin {
		return nil, errFallaInyectada
	}
	tx, err := f.real.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &faultyTx{Tx: tx}, nil
}

type faultyTx struct {
	pgx.Tx
}

func (t *faultyTx) Commit(ctx context.Context) error {
	_ = t.Tx.Rollback(ctx)
	return errFallaInyectada
}

// TestSinCruceClienteInternoPg verifica DEC-141: ninguna cuenta cruza entre
// `cliente` y un rol interno. El alta rechaza un rol del otro lado del tenant y
// el cambio de rol rechaza el cruce en las dos direcciones, sin tocar el IdP ni
// la asignación. Un cambio entre roles internos sigue permitido.
func TestSinCruceClienteInternoPg(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := prepararPoolGob(t, ctx)
	sembrarTenantGob(t, ctx, pool)
	tenantCliente := "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	if _, err := pool.Exec(ctx,
		`INSERT INTO identidad.tenant (id, nombre, tipo) VALUES ($1,'Transportes Demo','cliente')`, tenantCliente); err != nil {
		t.Fatalf("sembrar tenant cliente: %v", err)
	}
	svc := nuevoServicioGob(pool, pool, memory.New())
	alta := func(id string, rol autorizacion.Rol, tenant string) (autorizacion.Sujeto, error) {
		return svc.AltaSujeto(ctx, gobierno.AltaSujeto{
			Nombre: id, IdentificadorUsuario: id + "@demo.mx", Rol: rol, TenantID: tenant,
			ActorID: admin1, ActorEsAdmin: true,
		})
	}
	cambio := func(sujetoID string, rol autorizacion.Rol) error {
		return svc.ReemplazarRol(ctx, gobierno.ReemplazoRol{SujetoID: sujetoID, RolNuevo: rol, ActorID: admin1, ActorEsAdmin: true})
	}

	if _, err := alta("cli-en-ai27", autorizacion.RolCliente, tenantAI); !errors.Is(err, gobierno.ErrCruceAudiencia) {
		t.Errorf("alta de cliente en el tenant interno: err = %v, quiero ErrCruceAudiencia", err)
	}
	if _, err := alta("mon-en-cliente", autorizacion.RolMonitorista, tenantCliente); !errors.Is(err, gobierno.ErrCruceAudiencia) {
		t.Errorf("alta de monitorista en un tenant cliente: err = %v, quiero ErrCruceAudiencia", err)
	}

	interno, err := alta("mon", autorizacion.RolMonitorista, tenantAI)
	if err != nil {
		t.Fatalf("alta de monitorista: %v", err)
	}
	cliente, err := alta("cli", autorizacion.RolCliente, tenantCliente)
	if err != nil {
		t.Fatalf("alta de cliente: %v", err)
	}
	if err := cambio(interno.ID, autorizacion.RolCliente); !errors.Is(err, gobierno.ErrCruceAudiencia) {
		t.Errorf("interno → cliente: err = %v, quiero ErrCruceAudiencia", err)
	}
	if err := cambio(cliente.ID, autorizacion.RolMonitorista); !errors.Is(err, gobierno.ErrCruceAudiencia) {
		t.Errorf("cliente → interno: err = %v, quiero ErrCruceAudiencia", err)
	}
	assertConteo(t, ctx, pool, 0, `SELECT count(*) FROM identidad.asignacion_rol WHERE sujeto_id IN ($1,$2) AND revocado_en IS NOT NULL`, interno.ID, cliente.ID)
	assertConteo(t, ctx, pool, 2, `SELECT count(*) FROM identidad.sujeto`)

	if err := cambio(interno.ID, autorizacion.RolSupervisor); err != nil {
		t.Errorf("monitorista → supervisor debe seguir permitido: %v", err)
	}
}
