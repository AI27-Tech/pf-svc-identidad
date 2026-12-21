# pf-svc-identidad

Módulo de servicio **`identidad`** de AI27. Es dueño del **modelo de autorización**
(los nueve roles: los ocho de DEC-045, con los identificadores de DEC-053, y
`cotizacion` de DEC-148 #1; y el alcance de
monitoreo resuelto **en servidor**, DEC-053: "mis clientes" de cada Monitorista
y la unión por la jerarquía, que publica `alcance.cambiado` y sirve
`listarAlcances`, DEC-149 #18 a #20)
y del **ciclo de vida de sesión observable** (ADR 26), sobre un IdP con OIDC que
emite y firma los tokens. El adaptador implementado es **Keycloak** (DEC-062,
DEC-095).

`identidad` **no** es dueño de usuarios, credenciales, política de contraseña,
MFA ni firma: eso es del IdP. **No** decide autorización por petición; **emite
claims**. Es **hoja** del grafo de arquitectura (`reglas.yaml`: `identidad: []`):
no tiene aristas salientes hacia AI27.

Fuentes: [`docs/arquitectura/services/identidad.md`], [ADR 26] (revocación local),
[DEC-045] (ocho roles, más `cotizacion` por DEC-148 #1, y dos dimensiones de alcance), [DEC-053] (alcance en
servidor), [DEC-054] (`Audiencia`), [DEC-031] (segundo factor del IdP; sin OTP
propio), [DEC-062] / [ADR 32] (Keycloak on-premise, reemplazado en despliegue por [ADR 37]).

## Estado

Los casos de uso de sesión y de gobierno están implementados, con pruebas de
integración contra Postgres y contra Keycloak. El adaptador de Keycloak
(puerto `idp.IdentityProvider` e `idp.IdpAdmin`) vive en
`internal/idp/internal/kc`, con su fachada pública en `internal/idp/keycloak`,
y `cmd/api` lo cablea detrás de `IDENTIDAD_IDP`. El artefacto del realm y la
extensión Java que transporta el `sesion_id` están en `deploy/keycloak/`.

El ADR 37 (aceptado, DEC-147) lleva Argos a AWS y retoma Cognito como proveedor
de identidad; ese adaptador **no existe todavía** en este repo. Hoy el único
adaptador real es el de Keycloak.

`cmd/api` (standalone) cablea solo `IDP`, `BusPublisher` (doble en memoria) y,
si hay `IDENTIDAD_REDIS_URL`, la caché. **No** cablea `IDPAdmin` ni
`TokenParser`: en ese modo `emitirSesion` y `refrescarSesion` responden 501 y
las rutas de gobierno no se montan. La composición completa es de `core`.

## Superficie pública (`identidad.go`)

Las cuatro piezas de `00-indice.md`:

- `New(Pools, Deps) (*Module, error)`: construye el módulo. **No lee entorno**:
  recibe el pool del rol `svc_identidad` y las dependencias ya resueltas: `IDP`,
  `BusPublisher`, y las opcionales `Cache`, `IDPAdmin` y `TokenParser`.
- `Routes(mux, verificador, rev)`: monta las rutas de abajo. Las dos públicas son
  `emitirSesion` y `refrescarSesion`; el resto va protegido con
  `pf-pkg-platform-go/auth` (el verificador JWT **se consume, no se
  reimplementa**).
- `Workers() []worker.Worker`: el Relay de `outbox` de `identidad` (ADR 29).
  Sin consumidores: `identidad` consume cero eventos.
- `Consultas() ConsultasAPI`: casos de uso que `bff` consume en proceso (arista
  `bff → identidad`), separados en `Sesion()`, `Gobierno()`, `Alcances()` y
  `Revocacion()` (la superficie restringida de `operacion`, `catalogos` y
  `reportes`, DEC-051).

### Rutas

| Grupo | Rutas (`/api/v1/...`) |
|---|---|
| Sesión (públicas) | `POST /sesiones`, `POST /sesiones/refresh` |
| Sesión (protegidas) | `GET /sesiones/{id}`, `DELETE /sesiones/{id}`, `GET /sesiones/revocadas` |
| Alcances | `GET /alcances` (snapshot para las proyecciones de `operacion`, `reportes` y `mensajeria`, DEC-149 #20), `GET /alcances/propio` (el usuario lee su propio alcance, DEC-149 #24) |
| Sujetos | `GET`/`POST /sujetos`, `GET`/`PATCH`/`DELETE /sujetos/{id}`, `POST /sujetos/{id}/reactivacion`, `POST /sujetos/{id}/revocaciones`, `GET /sujetos/{id}/historial`, `PUT /sujetos/{id}/rol` |
| Alcance de un sujeto | `GET /sujetos/{id}/alcance`, `PUT /sujetos/{id}/alcance/{unidades,clientes,subordinados}` |
| Tenants | `GET /tenants`, `PUT`/`DELETE /tenants/{id}` |

Las rutas de sujetos, alcance propio y tenants solo se montan si `Deps.IDPAdmin`
está presente. La restricción por rol (`administrador`, con las excepciones del
`jefe_operativo` de DEC-142 #2 y DEC-149 #18) la aplica el servicio desde los
claims, no el enrutador.

### Eventos que publica (outbox)

`sesion.revocada`, `sujeto.creado`, `sujeto.desactivado`, `sujeto.reactivado`,
`rol.asignado`, `rol.revocado` y `alcance.cambiado`. Los cuatro de gobierno que
afectan a un sujeto existente llevan `idp_subject` en el payload (DEC-148 #59).

## Estructura

```
identidad.go            New, Routes, Workers, Consultas
consultas.go            fachada en proceso: sesión y revocación
consultas_gobierno.go   fachada en proceso: gobierno y alcances
ports.go                vacío: identidad es hoja, sin aristas salientes
cmd/api/                arranque standalone (I5): /health, /ready, /ready/cache, /ready/idp
idpconfig/              resolución de IDENTIDAD_IDP y IDENTIDAD_KEYCLOAK_* (compartida con core)
migrations/identidad/   0001 a 0012 (esquema identidad, rol svc_identidad, sesión, tenant, alcance, rol cotizacion)
deploy/keycloak/        realm-ai27.json y extensión Java (ai27-keycloak-ext)
internal/
  idp/                  puertos IdentityProvider e IdpAdmin: ÚNICO punto que conoce al proveedor
    memory/             doble en memoria (pruebas y desarrollo)
    idptest/            suite de contrato del puerto
    keycloak/           fachada pública del adaptador Keycloak (New, Probe, Config)
    internal/kc/        adaptador real contra Keycloak (OIDC, administración, telemetría, probe)
  autorizacion/         nueve roles, dos dimensiones de alcance, derivación de Audiencia
  claims/               composición de claims (función pura; emisión Y refresco)
  sesion/               ciclo de vida de sesión; revocación en dos pasos (ADR 26); caché (rediscache/)
  gobierno/             sujetos, roles, alcance y tenants, con su traza en cambio_identidad
  http/                 handlers de sesión y de gobierno
  archtest/             prueba de aislamiento del proveedor
```

## Sesión: dos superficies

`identidad.yaml` usa `/api/v1/sesiones` (plural): la colección administrable de
sesiones desde el servicio dueño. La superficie pública de `bff` usa
`/api/v1/sesion` (singular) para la sesión propia del llamante. Coexisten a
propósito.

## Revocación en dos pasos (ADR 26, identidad.md (h))

El orden es deliberado y está en el **código** (`internal/sesion/servicio.go`),
no sólo en un comentario:

1. **Local + evento en una sola transacción de Postgres**: se compromete la
   revocación en `identidad.sesion` y la fila `sesion.revocada` en `outbox`
   juntas (P17). Si falla, "no ocurrió".
2. **Revocar en el IdP** (idempotente). La revocación ya es efectiva en AI27 tras
   el paso 1; si el IdP falla, se reintenta.

`sesion.revocada` lleva payload mínimo (`sesion_id`, `revocada_en`, `expira_en`);
el motivo, sujeto, actor y claims quedan en `cambio_identidad` (auditoría local).

## Desarrollo local

Módulos privados del org, sin proxy público. Con el `go.work` **no versionado**
de `repos/` (sin `replace` en `go.mod`):

```sh
export GOPRIVATE='github.com/AI27-Tech/*'
export GOSUMDB=off
go build ./...
go test ./...
go vet ./...
go run ./cmd/api   # requiere IDENTIDAD_DATABASE_URL (rol svc_identidad)
```

Las pruebas de integración contra Keycloak (E4-T1 tarea 15) van tras el build
tag `integration` y requieren Docker. Levantan un Keycloak real con
testcontainers (`start-dev --import-realm`), importando
`deploy/keycloak/realm-ai27.json` y los usuarios de prueba de
`internal/idp/internal/kc/testdata/`. Sin Docker, cada caso hace `t.Skip`:

```sh
go test -tags integration ./internal/idp/internal/kc/...
```

Antes hay que compilar el JAR de la extensión (JDK 17 y Maven); sin el JAR, la
suite se omite sola:

```sh
mvn -B -f deploy/keycloak/extension/pom.xml clean package
```

La CI corre esa suite solo con `workflow_dispatch` (job `integration-keycloak`).
En cada push y PR corre build, vet, test, la integración de autorización con
Postgres (`go test -tags integration ./internal/autorizacion/...`), el build de
`cmd/api` y el arch-test:

```sh
go run github.com/AI27-Tech/pf-pkg-platform-go/tools/arch-test@v0.1.9 .
```

El artefacto del realm también se valida sin Docker con pruebas puras
(`realm_test.go`, `realm_prop_test.go`), que corren en `go test ./...`.

### Variables de entorno de `cmd/api`

Base:

| Variable | Default | Uso |
|---|---|---|
| `IDENTIDAD_ADDR` | `:8080` | Dirección de escucha |
| `IDENTIDAD_DATABASE_URL` | | Conexión con el rol `svc_identidad` |
| `IDENTIDAD_JWKS_URL` | | JWKS para verificar JWT en las rutas protegidas |
| `IDENTIDAD_AUDIENCIA` | `ai27-internal` | Audiencia esperada del JWT |
| `IDENTIDAD_REDIS_URL` | | Si existe, cablea la caché de sesión en Redis. Sin ella, todo se lee de Postgres. La caché nunca es fuente de verdad (ADR 26 §5) |
| `IDENTIDAD_IDP` | `memory` | `memory` (o ausente/vacío) usa el doble en memoria, con una advertencia de arranque; `keycloak` usa el adaptador real. Cualquier otro valor es error de arranque |

Con `IDENTIDAD_IDP=keycloak`, `idpconfig` exige todas estas variables y junta las
faltantes en un solo error, sin repetir valores:

- `IDENTIDAD_KEYCLOAK_TOKEN_URL`, `IDENTIDAD_KEYCLOAK_ADMIN_SESSIONS_URL`,
  `IDENTIDAD_KEYCLOAK_ADMIN_USERS_URL`, `IDENTIDAD_KEYCLOAK_ADMIN_GROUPS_URL`
- `IDENTIDAD_KEYCLOAK_CLIENT_ID`, `IDENTIDAD_KEYCLOAK_SERVICE_CLIENT_ID`,
  `IDENTIDAD_KEYCLOAK_ADMIN_CLIENT_ID`
- `IDENTIDAD_KEYCLOAK_CLIENT_SECRET`, `IDENTIDAD_KEYCLOAK_SERVICE_CLIENT_SECRET`,
  `IDENTIDAD_KEYCLOAK_ADMIN_CLIENT_SECRET`; cada una acepta el valor directo o
  `…_FILE` (archivo montado). Definir ambos es error
- `IDENTIDAD_KEYCLOAK_TIMEOUT` (`time.ParseDuration`, sin default)
- `IDENTIDAD_KEYCLOAK_REFRESH_URL` es opcional y por omisión toma `TOKEN_URL`

Con Keycloak, el arranque expone un check de alcanzabilidad en `/ready/idp`.
Los registros `/ready/idp` y `/ready/cache` son aparte: su caída no bloquea
`/ready`, que conserva `postgres:svc_identidad` como único check. El proceso
arranca aunque Keycloak no sea alcanzable.

## Convenciones

Identificadores en inglés salvo sustantivos de dominio (`sesion`, `sujeto`,
`asignacion_rol`, `alcance_tenant`, `Audiencia`, `unidad`, `cliente`);
comentarios, docstrings, README y commits en español (México)
(`naming-conventions.md`).

## Brechas y deuda

`REPORTE-BRECHAS.md` es un registro con fecha 2026-10-16 (contratos
`tracer.3`); varias de sus brechas ya se cerraron (rutas de sujetos, eventos de
gobierno, alcance). No lo uses como estado actual: el historial de cambios está
en `CHANGELOG.md`. El alcance no viaja en el token (DEC-053): se lee con
`obtenerAlcanceSujeto`, `obtenerMiAlcance` y `listarAlcances`, y se publica con
`alcance.cambiado`.

[`docs/arquitectura/services/identidad.md`], [ADR 26] (revocación local),
[DEC-045] (ocho roles, más `cotizacion` por DEC-148 #1, y dos dimensiones de alcance), [DEC-053] (alcance en
servidor), [DEC-054] (`Audiencia`), [DEC-031] (segundo factor del IdP; sin OTP
propio), [DEC-062] / [ADR 32] (Keycloak on-premise, reemplazado en despliegue por [ADR 37]).

## Estado

Los casos de uso de sesión y de gobierno están implementados, con pruebas de
integración contra Postgres y contra Keycloak. El adaptador de Keycloak
(puerto `idp.IdentityProvider` e `idp.IdpAdmin`) vive en
`internal/idp/internal/kc`, con su fachada pública en `internal/idp/keycloak`,
y `cmd/api` lo cablea detrás de `IDENTIDAD_IDP`. El artefacto del realm y la
extensión Java que transporta el `sesion_id` están en `deploy/keycloak/`.

El ADR 37 (aceptado, DEC-147) lleva Argos a AWS y retoma Cognito como proveedor
de identidad; ese adaptador **no existe todavía** en este repo. Hoy el único
adaptador real es el de Keycloak.

`cmd/api` (standalone) cablea solo `IDP`, `BusPublisher` (doble en memoria) y,
si hay `IDENTIDAD_REDIS_URL`, la caché. **No** cablea `IDPAdmin` ni
`TokenParser`: en ese modo `emitirSesion` y `refrescarSesion` responden 501 y
las rutas de gobierno no se montan. La composición completa es de `core`.

## Superficie pública (`identidad.go`)

Las cuatro piezas de `00-indice.md`:

- `New(Pools, Deps) (*Module, error)`: construye el módulo. **No lee entorno**:
  recibe el pool del rol `svc_identidad` y las dependencias ya resueltas: `IDP`,
  `BusPublisher`, y las opcionales `Cache`, `IDPAdmin` y `TokenParser`.
- `Routes(mux, verificador, rev)`: monta las rutas de abajo. Las dos públicas son
  `emitirSesion` y `refrescarSesion`; el resto va protegido con
  `pf-pkg-platform-go/auth` (el verificador JWT **se consume, no se
  reimplementa**).
- `Workers() []worker.Worker`: el Relay de `outbox` de `identidad` (ADR 29).
  Sin consumidores: `identidad` consume cero eventos.
- `Consultas() ConsultasAPI`: casos de uso que `bff` consume en proceso (arista
  `bff → identidad`), separados en `Sesion()`, `Gobierno()`, `Alcances()` y
  `Revocacion()` (la superficie restringida de `operacion`, `catalogos` y
  `reportes`, DEC-051).

### Rutas

| Grupo | Rutas (`/api/v1/...`) |
|---|---|
| Sesión (públicas) | `POST /sesiones`, `POST /sesiones/refresh` |
| Sesión (protegidas) | `GET /sesiones/{id}`, `DELETE /sesiones/{id}`, `GET /sesiones/revocadas` |
| Alcances | `GET /alcances` (snapshot para las proyecciones de `operacion`, `reportes` y `mensajeria`, DEC-149 #20), `GET /alcances/propio` (el usuario lee su propio alcance, DEC-149 #24) |
| Sujetos | `GET`/`POST /sujetos`, `GET`/`PATCH`/`DELETE /sujetos/{id}`, `POST /sujetos/{id}/reactivacion`, `POST /sujetos/{id}/revocaciones`, `GET /sujetos/{id}/historial`, `PUT /sujetos/{id}/rol` |
| Alcance de un sujeto | `GET /sujetos/{id}/alcance`, `PUT /sujetos/{id}/alcance/{unidades,clientes,subordinados}` |
| Tenants | `GET /tenants`, `PUT`/`DELETE /tenants/{id}` |

Las rutas de sujetos, alcance propio y tenants solo se montan si `Deps.IDPAdmin`
está presente. La restricción por rol (`administrador`, con las excepciones del
`jefe_operativo` de DEC-142 #2 y DEC-149 #18) la aplica el servicio desde los
claims, no el enrutador.

### Eventos que publica (outbox)

`sesion.revocada`, `sujeto.creado`, `sujeto.desactivado`, `sujeto.reactivado`,
`rol.asignado`, `rol.revocado` y `alcance.cambiado`. Los cuatro de gobierno que
afectan a un sujeto existente llevan `idp_subject` en el payload (DEC-148 #59).

## Estructura

```
identidad.go            New, Routes, Workers, Consultas
consultas.go            fachada en proceso: sesión y revocación
consultas_gobierno.go   fachada en proceso: gobierno y alcances
ports.go                vacío: identidad es hoja, sin aristas salientes
cmd/api/                arranque standalone (I5): /health, /ready, /ready/cache, /ready/idp
idpconfig/              resolución de IDENTIDAD_IDP y IDENTIDAD_KEYCLOAK_* (compartida con core)
migrations/identidad/   0001 a 0012 (esquema identidad, rol svc_identidad, sesión, tenant, alcance, rol cotizacion)
deploy/keycloak/        realm-ai27.json y extensión Java (ai27-keycloak-ext)
internal/
  idp/                  puertos IdentityProvider e IdpAdmin: ÚNICO punto que conoce al proveedor
    memory/             doble en memoria (pruebas y desarrollo)
    idptest/            suite de contrato del puerto
    keycloak/           fachada pública del adaptador Keycloak (New, Probe, Config)
    internal/kc/        adaptador real contra Keycloak (OIDC, administración, telemetría, probe)
  autorizacion/         nueve roles, dos dimensiones de alcance, derivación de Audiencia
  claims/               composición de claims (función pura; emisión Y refresco)
  sesion/               ciclo de vida de sesión; revocación en dos pasos (ADR 26); caché (rediscache/)
  gobierno/             sujetos, roles, alcance y tenants, con su traza en cambio_identidad
  http/                 handlers de sesión y de gobierno
  archtest/             prueba de aislamiento del proveedor
```

## Sesión: dos superficies

`identidad.yaml` usa `/api/v1/sesiones` (plural): la colección administrable de
sesiones desde el servicio dueño. La superficie pública de `bff` usa
`/api/v1/sesion` (singular) para la sesión propia del llamante. Coexisten a
propósito.

## Revocación en dos pasos (ADR 26, identidad.md (h))

El orden es deliberado y está en el **código** (`internal/sesion/servicio.go`),
no sólo en un comentario:

1. **Local + evento en una sola transacción de Postgres**: se compromete la
   revocación en `identidad.sesion` y la fila `sesion.revocada` en `outbox`
   juntas (P17). Si falla, "no ocurrió".
2. **Revocar en el IdP** (idempotente). La revocación ya es efectiva en AI27 tras
   el paso 1; si el IdP falla, se reintenta.

`sesion.revocada` lleva payload mínimo (`sesion_id`, `revocada_en`, `expira_en`);
el motivo, sujeto, actor y claims quedan en `cambio_identidad` (auditoría local).

## Desarrollo local

Módulos privados del org, sin proxy público. Con el `go.work` **no versionado**
de `repos/` (sin `replace` en `go.mod`):

```sh
export GOPRIVATE='github.com/AI27-Tech/*'
export GOSUMDB=off
go build ./...
go test ./...
go vet ./...
go run ./cmd/api   # requiere IDENTIDAD_DATABASE_URL (rol svc_identidad)
```

Las pruebas de integración contra Keycloak (E4-T1 tarea 15) van tras el build
tag `integration` y requieren Docker. Levantan un Keycloak real con
testcontainers (`start-dev --import-realm`), importando
`deploy/keycloak/realm-ai27.json` y los usuarios de prueba de
`internal/idp/internal/kc/testdata/`. Sin Docker, cada caso hace `t.Skip`:

```sh
go test -tags integration ./internal/idp/internal/kc/...
```

Antes hay que compilar el JAR de la extensión (JDK 17 y Maven); sin el JAR, la
suite se omite sola:

```sh
mvn -B -f deploy/keycloak/extension/pom.xml clean package
```

La CI corre esa suite solo con `workflow_dispatch` (job `integration-keycloak`).
En cada push y PR corre build, vet, test, la integración de autorización con
Postgres (`go test -tags integration ./internal/autorizacion/...`), el build de
`cmd/api` y el arch-test:

```sh
go run github.com/AI27-Tech/pf-pkg-platform-go/tools/arch-test@v0.1.9 .
```

El artefacto del realm también se valida sin Docker con pruebas puras
(`realm_test.go`, `realm_prop_test.go`), que corren en `go test ./...`.

### Variables de entorno de `cmd/api`

Base:

| Variable | Default | Uso |
|---|---|---|
| `IDENTIDAD_ADDR` | `:8080` | Dirección de escucha |
| `IDENTIDAD_DATABASE_URL` | | Conexión con el rol `svc_identidad` |
| `IDENTIDAD_JWKS_URL` | | JWKS para verificar JWT en las rutas protegidas |
| `IDENTIDAD_AUDIENCIA` | `ai27-internal` | Audiencia esperada del JWT |
| `IDENTIDAD_REDIS_URL` | | Si existe, cablea la caché de sesión en Redis. Sin ella, todo se lee de Postgres. La caché nunca es fuente de verdad (ADR 26 §5) |
| `IDENTIDAD_IDP` | `memory` | `memory` (o ausente/vacío) usa el doble en memoria, con una advertencia de arranque; `keycloak` usa el adaptador real. Cualquier otro valor es error de arranque |

Con `IDENTIDAD_IDP=keycloak`, `idpconfig` exige todas estas variables y junta las
faltantes en un solo error, sin repetir valores:

- `IDENTIDAD_KEYCLOAK_TOKEN_URL`, `IDENTIDAD_KEYCLOAK_ADMIN_SESSIONS_URL`,
  `IDENTIDAD_KEYCLOAK_ADMIN_USERS_URL`, `IDENTIDAD_KEYCLOAK_ADMIN_GROUPS_URL`
- `IDENTIDAD_KEYCLOAK_CLIENT_ID`, `IDENTIDAD_KEYCLOAK_SERVICE_CLIENT_ID`,
  `IDENTIDAD_KEYCLOAK_ADMIN_CLIENT_ID`
- `IDENTIDAD_KEYCLOAK_CLIENT_SECRET`, `IDENTIDAD_KEYCLOAK_SERVICE_CLIENT_SECRET`,
  `IDENTIDAD_KEYCLOAK_ADMIN_CLIENT_SECRET`; cada una acepta el valor directo o
  `…_FILE` (archivo montado). Definir ambos es error
- `IDENTIDAD_KEYCLOAK_TIMEOUT` (`time.ParseDuration`, sin default)
- `IDENTIDAD_KEYCLOAK_REFRESH_URL` es opcional y por omisión toma `TOKEN_URL`

Con Keycloak, el arranque expone un check de alcanzabilidad en `/ready/idp`.
Los registros `/ready/idp` y `/ready/cache` son aparte: su caída no bloquea
`/ready`, que conserva `postgres:svc_identidad` como único check. El proceso
arranca aunque Keycloak no sea alcanzable.

## Convenciones

Identificadores en inglés salvo sustantivos de dominio (`sesion`, `sujeto`,
`asignacion_rol`, `alcance_tenant`, `Audiencia`, `unidad`, `cliente`);
comentarios, docstrings, README y commits en español (México)
(`naming-conventions.md`).

## Brechas contractuales reportadas

Ver `REPORTE-BRECHAS.md`: faltan `/api/v1/sujetos`, `/api/v1/roles` y los eventos
`sujeto.*` / `rol.*` en `pf-pkg-contracts`; el esquema de seguridad aún se llama
`bearerCognito`; el alcance no viaja en el token (DEC-053): se lee con
`obtenerAlcanceSujeto` y `listarAlcances` y se publica con `alcance.cambiado`
(`tracer.41`, DEC-149).

[`docs/arquitectura/services/identidad.md`]: ../../docs/arquitectura/services/identidad.md
[ADR 26]: ../../docs/adr/0026-revocacion-local-de-sesiones.md
[ADR 32]: ../../docs/adr/0032-despliegue-v1-on-premise.md
[ADR 37]: ../../docs/adr/0037-despliegue-de-argos-en-aws.md
[DEC-045]: ../../argos-context/decision-log.md
[DEC-053]: ../../argos-context/decision-log.md
[DEC-054]: ../../argos-context/decision-log.md
[DEC-031]: ../../argos-context/decision-log.md
[DEC-062]: ../../argos-context/decision-log.md
