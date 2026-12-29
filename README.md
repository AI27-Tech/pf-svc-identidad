# pf-svc-identidad

Módulo de servicio **`identidad`** de AI27. Es dueño del **modelo de autorización**
(los nueve roles: los ocho de DEC-045, con los identificadores de DEC-053, y
`cotizacion` de DEC-148 #1; y el alcance de
monitoreo resuelto **en servidor**, DEC-053: desde `tracer.41`, "mis clientes"
de cada Monitorista y la unión por la jerarquía, que publica
`alcance.cambiado` y sirve `listarAlcances`, DEC-149 #18 a #20)
y del **ciclo de vida de sesión observable** (ADR 26), sobre un **IdP on-premise
con OIDC** que emite y firma los tokens (DEC-062; propuesta ADR 32: Keycloak).

`identidad` **no** es dueño de usuarios, credenciales, política de contraseña,
MFA ni firma: eso es del IdP. **No** decide autorización por petición; **emite
claims**. Es **hoja** del grafo de arquitectura (`reglas.yaml`: `identidad: []`):
no tiene aristas salientes hacia AI27.

Fuentes: [`docs/arquitectura/services/identidad.md`], [ADR 26] (revocación local),
[DEC-045] (ocho roles, más `cotizacion` por DEC-148 #1, y dos dimensiones de alcance), [DEC-053] (alcance en
servidor), [DEC-054] (`Audiencia`), [DEC-031] (segundo factor del IdP; sin OTP
propio), [DEC-062] / [ADR 32] (on-premise, sin AWS ni Cognito).

## Estado

**Scaffolding inicial** (DEC-049: `identidad` avanza en paralelo a `catalogos` +
`operacion`). La estructura y las costuras están; la lógica de negocio real
todavía no. El **adaptador de Keycloak** (puerto `idp.IdentityProvider`) ya está
implementado bajo `internal/idp/internal/kc`, con su fachada pública en
`internal/idp/keycloak` y cableado en `cmd/api` detrás de `IDENTIDAD_IDP`. El
**artefacto del realm** (`deploy/keycloak/realm-ai27.json`) y la **prueba de
integración** contra Keycloak (`-tags integration`) ya están escritos tras
resolverse DEC-071/072/073/074; queda como ejecución pendiente correrlos contra
la versión fijada de Keycloak (A-7) y finalizar el permiso mínimo de la cuenta
de servicio para revocar (ver `REPORTE-BRECHAS.md` §3.1).

## Superficie pública (`identidad.go`)

Las cuatro piezas de `00-indice.md`:

- `New(Pools, Deps) (*Module, error)` — construye el módulo. **No lee entorno**:
  recibe pools y dependencias ya resueltas (el IdP tras su puerto, el publicador
  del bus, la caché opcional).
- `Routes(mux, verificador, rev)` — monta las cinco operaciones de sesiones.
  `emitirSesion` y `refrescarSesion` son públicas; `revocarSesion`,
  `obtenerSesion` y `listarSesionesRevocadas` van protegidas con
  `pf-pkg-platform-go/auth` (el verificador JWT **se consume, no se
  reimplementa**).
- `Workers() []worker.Worker` — el Relay de `outbox` de `identidad` (ADR 29).
  Sin consumidores: `identidad` consume cero eventos.
- `Consultas() ConsultasAPI` — casos de uso que `bff` consume en proceso
  (arista `bff → identidad`).

## Estructura

```
identidad.go            New, Routes, Workers, Consultas
ports.go                vacío: identidad es hoja, sin aristas salientes
cmd/api/                arranque standalone (I5): /health, /ready
cmd/pretoken/           Lambda del trigger de pre-generación de token de Cognito (E4-T9)
migrations/identidad/   0001_init.sql (esquema identidad, rol svc_identidad, tablas)
internal/
  idp/                  puerto IdentityProvider — ÚNICO punto que conoce al proveedor
    memory/             doble en memoria (pruebas y desarrollo)
    idptest/            suite de contrato del puerto
    keycloak/           fachada pública del adaptador Keycloak (New, Probe, Config)
    internal/kc/        adaptador real contra Keycloak (OIDC, telemetría, probe)
  autorizacion/         nueve roles, dos dimensiones de alcance, derivación de Audiencia
  claims/               composición de claims (función pura; emisión Y refresco)
  pretoken/             evento V2_0 de Cognito → claims y scopes de AI27 (función pura)
  sesion/               ciclo de vida de sesión; revocación en dos pasos (ADR 26)
  gobierno/             /sujetos y /roles — BRECHA contractual, puerto vacío
  http/                 handlers de las cinco operaciones de sesiones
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
de `repos/`:

```sh
export GOPRIVATE='github.com/AI27-Tech/*'
export GOSUMDB=off
go build ./...
go test ./...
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

El artefacto del realm también se valida sin Docker con pruebas puras
(`realm_test.go`, `realm_prop_test.go`), que corren en `go test ./...`.

### Variables de entorno de `cmd/api`

Base (comportamiento standalone, sin cambios): `IDENTIDAD_ADDR` (default
`:8080`), `IDENTIDAD_DATABASE_URL`, `IDENTIDAD_JWKS_URL`, `IDENTIDAD_AUDIENCIA`.

Selección del proveedor de identidad:

- `IDENTIDAD_IDP` — `memory` (o ausente/vacío) usa el doble en memoria;
  `keycloak` usa el adaptador real. Cualquier otro valor es error de arranque.

Con `IDENTIDAD_IDP=keycloak`, el adaptador se configura con (nombres propuestos,
A-15, pendientes de validación de Arquitectura):

- `IDENTIDAD_KEYCLOAK_TOKEN_URL`, `IDENTIDAD_KEYCLOAK_ADMIN_SESSIONS_URL`
- `IDENTIDAD_KEYCLOAK_REFRESH_URL` (opcional; por omisión toma `TOKEN_URL`)
- `IDENTIDAD_KEYCLOAK_CLIENT_ID`, `IDENTIDAD_KEYCLOAK_SERVICE_CLIENT_ID`
- `IDENTIDAD_KEYCLOAK_CLIENT_SECRET` / `…_FILE`,
  `IDENTIDAD_KEYCLOAK_SERVICE_CLIENT_SECRET` / `…_FILE` (archivo montado o valor
  directo; definir ambos es error)
- `IDENTIDAD_KEYCLOAK_TIMEOUT` (obligatorio, `time.ParseDuration`, sin default)

Con Keycloak, el arranque loguea `proveedor de identidad: keycloak` y expone un
check de alcanzabilidad en `/ready/idp` (registro aparte: su caída no bloquea
`/ready`, que conserva `postgres:svc_identidad` como único check). El proceso
arranca aunque Keycloak no sea alcanzable.

### Primer acceso asistido en Cognito (`cmd/alta-asistida`)

Temporal hasta DEC-076 (DEC-188 #3). Un administrador la corre en su
terminal, **con el usuario presente**, después de darlo de alta en el panel. El
alta (`CrearUsuario`) deja al usuario con una contraseña temporal que nadie
conoce; la herramienta la reemplaza.

```sh
eval "$(aws configure export-credentials --profile <perfil-admin> --format env)"
IDENTIDAD_IDP=cognito \
IDENTIDAD_COGNITO_USER_POOL_ID=<pool> IDENTIDAD_COGNITO_CLIENT_ID=<cliente> \
IDENTIDAD_COGNITO_REGION=us-east-1 IDENTIDAD_COGNITO_TIMEOUT=10s \
go run ./cmd/alta-asistida <usuario>
```

Qué pasa:

1. Revisa que el usuario exista, esté habilitado y no tenga TOTP. Si ya lo
   tiene, se detiene sin cambiar nada.
2. Fija una contraseña temporal nueva y pide la contraseña del usuario dos
   veces, sin eco.
3. Muestra el secreto TOTP y la URI `otpauth://` para la app autenticadora (no
   hay QR en terminal: se captura el secreto a mano o se genera el QR con la
   URI). El reto de Cognito vence en unos 3 minutos.
4. Pide el primer código, lo verifica y revoca la sesión que resulta: la
   herramienta no deja sesiones vivas.

No imprime contraseñas ni tokens; el secreto TOTP solo sale en la pantalla. Si
algo falla a medias (código mal tecleado, reto vencido), se vuelve a correr.
Pide una terminal: no acepta la contraseña por tubería.

Permisos de AWS de quien la corre, sobre el ARN del pool:
`cognito-idp:AdminGetUser`, `AdminSetUserPassword`, `AdminInitiateAuth`,
`AdminRespondToAuthChallenge`, `AdminSetUserMFAPreference` y
`AdminRevokeUserSession`. `AssociateSoftwareToken` y `VerifySoftwareToken` se
autorizan con la sesión del reto, no con IAM.

Las pruebas de integración de la administración y de esta herramienta corren
contra un pool desechable con `IDENTIDAD_COGNITO_IT_USER_POOL_ID`,
`IDENTIDAD_COGNITO_IT_CLIENT_ID` e `IDENTIDAD_COGNITO_IT_REGION`; crean usuarios
`it-admin-…` y los borran al final:

```sh
go test -tags integration -run 'Admin|AltaAsistida' ./internal/idp/internal/cognito/

## Trigger de pre-generación de token de Cognito (`cmd/pretoken`, E4-T9)

Binario de Lambda que compone los claims de AI27 en el access token de Cognito,
en la emisión y en cada refresco (ADR 16, DEC-188 #1). La lógica es la función
pura `internal/pretoken.Componer`; `cmd/pretoken` solo la envuelve y escribe una
línea de log JSON por invocación (`triggerSource`, `resultado`, `motivo`,
`latencia_ms`).

- Evento `V2_0`. Atiende `TokenGeneration_Authentication`,
  `TokenGeneration_RefreshTokens` y `TokenGeneration_NewPasswordChallenge`;
  cualquier otro origen falla y Cognito no emite token.
- Access token: `tenant_id` (de `custom:tenant_id`), `rol` (el único grupo de
  rol), `audiencia` (derivada del rol), `sesion_id` (de `clientMetadata` en la
  emisión, de `custom:sesion_id` en el refresco) y `aud` (el `clientId`).
  Agrega el *scope* `ai27/portal` o `ai27/interno` según la `Audiencia` y
  suprime `aws.cognito.signin.user.admin`. El ID token no cambia.
- Falla cerrado sin `tenant_id`, sin `sesion_id` o con cero o más de un grupo de
  rol (DEC-084 pendiente).

Runtime propuesto: `provided.al2023` sobre `arm64`, handler `bootstrap`
(por confirmar con Infraestructura). Compilación del artefacto:

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -tags lambda.norpc -trimpath -ldflags='-s -w' -o bootstrap ./cmd/pretoken
zip pretoken.zip bootstrap
```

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
[DEC-045]: ../../.kiro/steering/decision-log.md
[DEC-053]: ../../.kiro/steering/decision-log.md
[DEC-054]: ../../.kiro/steering/decision-log.md
[DEC-031]: ../../.kiro/steering/decision-log.md
[DEC-062]: ../../.kiro/steering/decision-log.md
