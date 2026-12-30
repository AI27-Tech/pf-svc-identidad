package cognito

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"

	"github.com/aws/aws-sdk-go-v2/aws"
	cip "github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider"
	"github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider/types"
	"github.com/google/uuid"

	"github.com/AI27-Tech/pf-svc-identidad/internal/idp"
)

// Administración de usuarios y grupos sobre Cognito (idp.IdpAdmin, E4-T11).
//
// Identificar al usuario: el puerto recibe el `sub` (DEC-072), pero las API
// Admin* piden `Username`. En un pool sin alias Cognito NO acepta el `sub` como
// `Username`: todas responden UserNotFoundException (medido el 2026-12-23 en el
// pool desechable de E4-T8 con AdminGetUser, AdminAddUserToGroup,
// AdminRemoveUserFromGroup, AdminDisableUser, AdminEnableUser,
// AdminUpdateUserAttributes y AdminSetUserPassword). Por eso cada operación
// sobre un usuario existente resuelve primero el `Username` con ListUsers y el
// filtro `sub = "<sub>"`: una llamada más por operación, contra la cuota de
// ListUsers (categoría de lectura de usuarios), que es más baja que la de las
// Admin* de escritura.
//
// Errores: un error de la API de Cognito es ErrProveedorNoDisponible
// (reintentable) y el gobierno reintenta la sincronización. Las dos condiciones
// PERMANENTES tienen centinela propio (DEC-192 #1): el usuario que ya existe con
// otro tenant o rol es ErrConflicto, y un `sub` que no está en el pool es
// ErrUsuarioNoEncontrado. Reintentarlas no converge.
//
// Los grupos de Cognito se llaman como el rol (DEC-053), igual que en Keycloak.

// atributoTenant es el atributo del tenant del usuario (E4-T1). El trigger lo
// lee para el claim `tenant_id`.
const atributoTenant = "custom:tenant_id"

// contrasenaTemporal devuelve una contraseña de un solo uso que cumple la
// política por omisión de Cognito (8 o más, con mayúscula, minúscula, número y
// símbolo): 128 bits de crypto/rand en base32 (mayúsculas y dígitos) más un
// sufijo fijo que garantiza las otras clases sin restar entropía.
func contrasenaTemporal() string {
	return rand.Text() + "a1!"
}

// CrearUsuario da de alta con AdminCreateUser (MessageAction=SUPPRESS: Cognito
// no manda correo) y una contraseña temporal que nadie conoce; el primer acceso
// asistido la reemplaza (DEC-188 #3). Luego agrega al grupo del rol.
//
// Es idempotente: si el usuario ya existe, devuelve su `sub` y completa el
// grupo si una corrida anterior falló antes de agregarlo. Si existe con otro
// tenant u otro rol, no es la misma alta: falla sin tocarlo, para no ligar el
// sujeto local a un usuario ajeno ni dejarlo en dos grupos de rol (DEC-084).
func (a *adapter) CrearUsuario(ctx context.Context, u idp.NuevoUsuario) (string, error) {
	var sub string
	err := a.ejecutar(ctx, opCrearUsuario, func(ctx context.Context) (err error) {
		sub, err = a.crearUsuario(ctx, u)
		return err
	})
	if err != nil {
		return "", err
	}
	return sub, nil
}

func (a *adapter) crearUsuario(ctx context.Context, u idp.NuevoUsuario) (string, error) {
	out, err := a.api.AdminCreateUser(ctx, &cip.AdminCreateUserInput{
		UserPoolId:        aws.String(a.cfg.UserPoolID),
		Username:          aws.String(u.Usuario),
		TemporaryPassword: aws.String(contrasenaTemporal()),
		MessageAction:     types.MessageActionTypeSuppress,
		UserAttributes: []types.AttributeType{
			{Name: aws.String(atributoTenant), Value: aws.String(u.TenantID)},
			{Name: aws.String("name"), Value: aws.String(u.Nombre)},
		},
	})
	var existe *types.UsernameExistsException
	if errors.As(err, &existe) {
		return a.altaExistente(ctx, u)
	}
	if err != nil {
		return "", err
	}
	sub := atributo(out.User.Attributes, "sub")
	if sub == "" {
		return "", fallo{cat: proveedorNoDisponible, causa: causaCuerpoInv}
	}
	return sub, a.agregarAGrupo(ctx, u.Usuario, u.Rol)
}

// altaExistente es la rama idempotente de CrearUsuario.
func (a *adapter) altaExistente(ctx context.Context, u idp.NuevoUsuario) (string, error) {
	got, err := a.api.AdminGetUser(ctx, &cip.AdminGetUserInput{UserPoolId: aws.String(a.cfg.UserPoolID), Username: aws.String(u.Usuario)})
	if err != nil {
		return "", err
	}
	sub := atributo(got.UserAttributes, "sub")
	if sub == "" {
		return "", fallo{cat: proveedorNoDisponible, causa: causaCuerpoInv}
	}
	if atributo(got.UserAttributes, atributoTenant) != u.TenantID {
		slog.WarnContext(ctx, "idp/cognito: CrearUsuario: el usuario ya existe con otro tenant; no se reutiliza")
		return "", fallo{cat: conflicto}
	}
	grupos, err := a.api.AdminListGroupsForUser(ctx, &cip.AdminListGroupsForUserInput{UserPoolId: aws.String(a.cfg.UserPoolID), Username: aws.String(u.Usuario)})
	if err != nil {
		return "", err
	}
	switch {
	case len(grupos.Groups) == 0:
		// Una corrida anterior creó el usuario y falló al agregarlo al grupo.
		return sub, a.agregarAGrupo(ctx, u.Usuario, u.Rol)
	case len(grupos.Groups) == 1 && aws.ToString(grupos.Groups[0].GroupName) == u.Rol:
		return sub, nil
	default:
		slog.WarnContext(ctx, "idp/cognito: CrearUsuario: el usuario ya existe con otro rol; no se reutiliza")
		return "", fallo{cat: conflicto}
	}
}

// DeshabilitarUsuario llama a AdminDisableUser. Con el seguimiento de sesiones,
// Cognito revoca además todas las sesiones del usuario; eso no sustituye la
// revocación local de ADR 26. Idempotente (medido).
func (a *adapter) DeshabilitarUsuario(ctx context.Context, idpSubject string) error {
	return a.ejecutar(ctx, opDeshabilitarUsuario, func(ctx context.Context) error {
		usuario, err := a.username(ctx, idpSubject)
		if err != nil {
			return err
		}
		_, err = a.api.AdminDisableUser(ctx, &cip.AdminDisableUserInput{UserPoolId: aws.String(a.cfg.UserPoolID), Username: aws.String(usuario)})
		return err
	})
}

// HabilitarUsuario llama a AdminEnableUser. Idempotente (medido).
func (a *adapter) HabilitarUsuario(ctx context.Context, idpSubject string) error {
	return a.ejecutar(ctx, opHabilitarUsuario, func(ctx context.Context) error {
		usuario, err := a.username(ctx, idpSubject)
		if err != nil {
			return err
		}
		_, err = a.api.AdminEnableUser(ctx, &cip.AdminEnableUserInput{UserPoolId: aws.String(a.cfg.UserPoolID), Username: aws.String(usuario)})
		return err
	})
}

// MoverDeGrupo quita el grupo del rol anterior y DESPUÉS agrega el nuevo
// (DEC-084), para no dejar nunca al usuario en dos grupos de rol. Si falla
// entre los dos pasos, el usuario queda sin rol (el trigger no le emite token:
// falla cerrado) y el error es reintentable. No hay compensación: reintentar
// converge, porque quitar un grupo que ya no tiene y agregar uno que ya tiene
// son éxito en Cognito (medido).
func (a *adapter) MoverDeGrupo(ctx context.Context, idpSubject, rolAnterior, rolNuevo string) error {
	return a.ejecutar(ctx, opMoverDeGrupo, func(ctx context.Context) error {
		usuario, err := a.username(ctx, idpSubject)
		if err != nil {
			return err
		}
		if rolAnterior != "" {
			if _, err := a.api.AdminRemoveUserFromGroup(ctx, &cip.AdminRemoveUserFromGroupInput{
				UserPoolId: aws.String(a.cfg.UserPoolID), Username: aws.String(usuario), GroupName: aws.String(rolAnterior),
			}); err != nil {
				return err
			}
		}
		return a.agregarAGrupo(ctx, usuario, rolNuevo)
	})
}

// ActualizarNombre cambia solo el atributo `name`. No toca el `Username`
// (inmutable en V1, DEC-139 #5) ni `custom:tenant_id`. Idempotente.
func (a *adapter) ActualizarNombre(ctx context.Context, idpSubject, nombre string) error {
	return a.ejecutar(ctx, opActualizarNombre, func(ctx context.Context) error {
		usuario, err := a.username(ctx, idpSubject)
		if err != nil {
			return err
		}
		_, err = a.api.AdminUpdateUserAttributes(ctx, &cip.AdminUpdateUserAttributesInput{
			UserPoolId:     aws.String(a.cfg.UserPoolID),
			Username:       aws.String(usuario),
			UserAttributes: []types.AttributeType{{Name: aws.String("name"), Value: aws.String(nombre)}},
		})
		return err
	})
}

func (a *adapter) agregarAGrupo(ctx context.Context, usuario, rol string) error {
	_, err := a.api.AdminAddUserToGroup(ctx, &cip.AdminAddUserToGroupInput{
		UserPoolId: aws.String(a.cfg.UserPoolID), Username: aws.String(usuario), GroupName: aws.String(rol),
	})
	return err
}

// username resuelve el `Username` de Cognito desde el `sub` con ListUsers. El
// `sub` de Cognito es un UUID; validarlo antes de armar el filtro impide que un
// valor con comillas cambie la consulta.
//
// Un `sub` que no es UUID tampoco puede estar en el pool (p. ej. el de otro
// proveedor o el del doble en memoria), así que es ErrUsuarioNoEncontrado igual
// que el que no aparece: las dos son permanentes y reintentar no las resuelve
// (DEC-192 #1).
func (a *adapter) username(ctx context.Context, sub string) (string, error) {
	if _, err := uuid.Parse(sub); err != nil {
		return "", fallo{cat: usuarioNoEncontrado}
	}
	out, err := a.api.ListUsers(ctx, &cip.ListUsersInput{
		UserPoolId:      aws.String(a.cfg.UserPoolID),
		Filter:          aws.String(`sub = "` + sub + `"`),
		Limit:           aws.Int32(1),
		AttributesToGet: []string{"sub"},
	})
	if err != nil {
		return "", err
	}
	if len(out.Users) == 0 || aws.ToString(out.Users[0].Username) == "" {
		slog.WarnContext(ctx, "idp/cognito: no hay usuario con ese sub en el pool")
		return "", fallo{cat: usuarioNoEncontrado}
	}
	return aws.ToString(out.Users[0].Username), nil
}

func atributo(attrs []types.AttributeType, nombre string) string {
	for _, at := range attrs {
		if aws.ToString(at.Name) == nombre {
			return aws.ToString(at.Value)
		}
	}
	return ""
}
