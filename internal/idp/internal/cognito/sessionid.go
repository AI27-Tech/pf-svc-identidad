package cognito

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

// El IdpSessionID que devuelve este adaptador es opaco para el resto de
// `identidad` y tiene la forma `<username>:<sid>`.
//
// Por qué lleva el username: AdminRevokeUserSession pide `Username` además del
// `SessionId` (medido en E4-T8), y Revoke solo recibe el IdpSessionID. Meter los
// dos en el valor opaco evita cambiar el puerto y la tabla `sesion` (E4-T10).
//
// Por qué el separador `:` es seguro: el `sid` de Cognito son 28 letras
// minúsculas y dígitos (documentación del SDK, AdminRevokeUserSessionInput;
// medido: `tkn…`), así que nunca contiene `:`. Se parte en el ÚLTIMO `:` y el
// username puede traer cualquier carácter, incluido `:`.
const separadorSesion = ":"

// largoSid es el largo del SessionId de Cognito (prefijo `tkn` o `sso` + 25).
const largoSid = 28

var errIdpSessionIDInvalido = errors.New("idp/cognito: idp_session_id con formato inválido")

// encodeIdpSessionID arma el IdpSessionID opaco. Falla si alguna parte no es
// válida, para no registrar en la fila un valor con el que no se podrá revocar.
func encodeIdpSessionID(username, sid string) (string, error) {
	if username == "" || !sidValido(sid) {
		return "", errIdpSessionIDInvalido
	}
	return username + separadorSesion + sid, nil
}

// parseIdpSessionID separa el username y el sid de un IdpSessionID de este
// adaptador. Rechaza cualquier valor que encodeIdpSessionID no produciría (por
// ejemplo, un `session_state` de Keycloak que quedó en una fila antigua).
func parseIdpSessionID(id string) (username, sid string, err error) {
	i := strings.LastIndex(id, separadorSesion)
	if i <= 0 {
		return "", "", errIdpSessionIDInvalido
	}
	username, sid = id[:i], id[i+1:]
	if !sidValido(sid) {
		return "", "", errIdpSessionIDInvalido
	}
	return username, sid, nil
}

func sidValido(sid string) bool {
	if len(sid) != largoSid {
		return false
	}
	for _, r := range sid {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// claimsSesion son los dos claims del access token de Cognito que el adaptador
// necesita para armar el IdpSessionID.
type claimsSesion struct {
	Sid      string `json:"sid"`
	Username string `json:"username"`
}

// leerClaimsSesion decodifica el payload del access token SIN verificar la firma.
//
// Por qué no se verifica: el token llega en la respuesta de una llamada que
// `identidad` hizo a Cognito por TLS y firmada con SigV4; no viene del usuario.
// Aquí no se autentica a nadie con ese token, solo se lee el id de la sesión que
// Cognito acaba de crear. La verificación de firma, emisor y vigencia la hace
// cada consumidor con pf-pkg-platform-go/auth (E4-T12).
func leerClaimsSesion(accessToken string) (claimsSesion, error) {
	partes := strings.Split(accessToken, ".")
	if len(partes) != 3 {
		return claimsSesion{}, errors.New("idp/cognito: access token no es un JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(partes[1])
	if err != nil {
		return claimsSesion{}, errors.New("idp/cognito: payload del access token ilegible")
	}
	var c claimsSesion
	if err := json.Unmarshal(payload, &c); err != nil {
		return claimsSesion{}, errors.New("idp/cognito: payload del access token ilegible")
	}
	return c, nil
}
