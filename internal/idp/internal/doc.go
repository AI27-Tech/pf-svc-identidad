// Package internal alberga el adaptador CONCRETO del IdP on-premise con OIDC.
//
// El IdP de V1 es Keycloak (confirmado 2026-10-08, pendiente de asentar en
// decision-log). El adaptador vive bajo este árbol:
//
//   - internal/idp/internal/kc: la implementación contra Keycloak (configuración,
//     clasificación de respuestas, Issue/Refresh/Revoke, token de servicio,
//     telemetría y probe de alcanzabilidad). Es el ÚNICO lugar del módulo que
//     conoce el protocolo OIDC y los endpoints del proveedor (restricción del
//     scaffold, §A.5 R2, verificada por internal/archtest).
//
//   - internal/idp/keycloak: la fachada pública que la raíz de composición
//     (cmd/api) importa para construir el adaptador. No contiene lógica ni tipos
//     de terceros; sólo reexporta New, Probe y el tipo Config.
//
//   - internal/idp/internal/cognito: la implementación contra Amazon Cognito
//     (E4-T10, DEC-188). Es el ÚNICO paquete del módulo que puede importar el
//     SDK de AWS v2; internal/archtest lo verifica. Su fachada pública es
//     internal/idp/cognito.
//
// Los adaptadores implementan idp.IdentityProvider y pasan la suite de contrato
// idp/idptest sin cambios. La selección entre ellos es solo por configuración
// (IDENTIDAD_IDP); Keycloak se conserva para desarrollo local.
package internal
