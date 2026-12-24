// Package cognito implementa el adaptador de Amazon Cognito del puerto
// idp.IdentityProvider (E4-T10). Es el ÚNICO paquete del módulo que importa el
// SDK de AWS (github.com/aws/aws-sdk-go-v2/...), regla que verifica
// internal/archtest.
//
// Las llamadas son de servidor (AdminInitiateAuth, AdminRespondToAuthChallenge,
// AdminRevokeUserSession, AdminUpdateUserAttributes y, para IdpAdmin, las Admin*
// de usuarios y grupos más ListUsers, E4-T11) firmadas con las
// credenciales de la cadena por omisión del SDK: en ECS, el rol de la tarea de
// `core` (DEC-188 #5). El navegador nunca habla con Cognito.
package cognito

import (
	"fmt"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/metric"
)

// Config agrupa la configuración del adaptador de Cognito. Son obligatorios
// UserPoolID, ClientID y Timeout.
//
// No hay secreto de cliente: el cliente de servidor no lo tiene (E4-T8). Con
// secreto, REFRESH_TOKEN_AUTH exige un SECRET_HASH calculado con el nombre de
// usuario, que Refresh no conoce (solo recibe el refresh token); soportarlo no es
// barato y se omite hasta que un cliente lo necesite.
type Config struct {
	// UserPoolID es el id del user pool (`<region>_<id>`).
	UserPoolID string
	// ClientID es el cliente de aplicación de servidor (sin secreto) con
	// ALLOW_ADMIN_USER_PASSWORD_AUTH y ALLOW_REFRESH_TOKEN_AUTH.
	ClientID string
	// Region es opcional. Vacía, se toma la de la configuración de AWS del
	// entorno (AWS_REGION o el perfil).
	Region string
	// Timeout es el presupuesto de cada operación del puerto. Debe ser > 0.
	Timeout time.Duration
	// HTTPClient es el cliente de la sonda. Si es nil, se usa uno por omisión.
	HTTPClient *http.Client
	// MeterProvider es el proveedor de métricas OTel. Si es nil, se usa el global.
	MeterProvider metric.MeterProvider
}

// Validate verifica los campos obligatorios. El error nombra los campos, nunca
// sus valores.
func (c Config) Validate() error {
	var faltan []string
	if c.UserPoolID == "" {
		faltan = append(faltan, "UserPoolID")
	}
	if c.ClientID == "" {
		faltan = append(faltan, "ClientID")
	}
	if c.Timeout <= 0 {
		faltan = append(faltan, "Timeout")
	}
	if len(faltan) > 0 {
		return fmt.Errorf("idp/cognito: configuración incompleta o inválida: %v", faltan)
	}
	return nil
}
