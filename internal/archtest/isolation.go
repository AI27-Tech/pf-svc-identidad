// Package archtest implementa pruebas de aislamiento y arquitectura del módulo
// idp, verificando que NINGÚN código fuera de internal/idp/internal conoce
// detalles de implementación del IdP (en particular, bibliotecas de terceros
// como Keycloak SDK, AWS SDK, etc.) ni enpoints/protocolos internos del
// proveedor.
package archtest

var (
	// ListaDeBibliotecasIdP son los prefijos de importación prohibidos fuera
	// de internal/idp/internal. Estos son los módulos de terceros que implementan
	// adaptadores específicos del IdP y deben estar completamente aislados.
	ListaDeBibliotecasIdP = []string{
		// Keycloak
		"github.com/Nerzal/gocloak",
		// Otros posibles adaptadores aquí, a medida que se agreguen
	}

	// PrefijosAWSV1 son los prefijos de AWS SDK v1 (deprecated).
	PrefijosAWSV1 = []string{
		"github.com/aws/aws-sdk-go",
	}

	// PrefijosAWSV2 son los prefijos de AWS SDK v2.
	PrefijosAWSV2 = []string{
		"github.com/aws/aws-sdk-go-v2",
		"github.com/aws/smithy-go", // runtime del SDK v2 (tipos de error)
	}

	// PrefijoDImplementacionIdP es el prefijo permitido donde viven los
	// adaptadores concretos del IdP.
	PrefijoDImplementacionIdP = "github.com/AI27-Tech/pf-svc-identidad/internal/idp/internal"

	// PrefijoImplementacionCognito es el ÚNICO paquete que puede importar el SDK
	// de AWS v2: el adaptador de Cognito (E4-T10, DEC-188).
	PrefijoImplementacionCognito = "github.com/AI27-Tech/pf-svc-identidad/internal/idp/internal/cognito"
)

// awsProhibido dice si el import de AWS viola la Regla B en el paquete pkg: el
// SDK v1 está prohibido en todo el módulo; el v2, fuera del adaptador de Cognito.
func awsProhibido(pkg, imp string) bool {
	if hasAnyPrefix(imp, PrefijosAWSV1) && !hasAnyPrefix(imp, PrefijosAWSV2) {
		return true
	}
	return hasAnyPrefix(imp, PrefijosAWSV2) && !hasPrefix(pkg, PrefijoImplementacionCognito)
}

// violations retorna un slice de mensajes de violación detectadas. El argumento
// pkg es el nombre de un paquete (p. ej. "github.com/AI27-Tech/pf-svc-identidad/cmd/api"),
// e imports es la lista de imports de ese paquete.
//
// La regla es:
//   - Regla A: Cualquier import de ListaDeBibliotecasIdP fuera de PrefijoDImplementacionIdP es violación.
//   - Regla B: el SDK de AWS v1 está prohibido en todo el módulo, y el v2 fuera
//     de PrefijoImplementacionCognito (E4-T10; antes, V1 sin AWS por DEC-062).
//   - Regla E (E4-T3 tarea 5.2): sesiontest solo puede ser importado desde pruebas; ningun
//     paquete productivo puede importarlo. sesiontest contiene soporte de pruebas
//     (dobles, propuestas de Kiro) que es SCAFFOLD hasta que sus opciones sean aprobadas.
//
// Retorna un slice vacío si no hay violaciones.
func violations(pkg string, imports []string) []string {
	var viols []string
	isImplementation := hasPrefix(pkg, PrefijoDImplementacionIdP)

	for _, imp := range imports {
		// Regla A: bibliotecas de IdP fuera de la implementación
		if !isImplementation && hasAnyPrefix(imp, ListaDeBibliotecasIdP) {
			viols = append(viols, pkg+" importa "+imp+" (prohibido fuera de internal/idp/internal)")
		}

		// Regla B: AWS solo en el adaptador de Cognito
		if awsProhibido(pkg, imp) {
			viols = append(viols, pkg+" importa "+imp+" (AWS prohibido fuera de internal/idp/internal/cognito)")
		}

		// Regla E: sesiontest solo para pruebas (no productivo)
		if hasPrefix(imp, "github.com/AI27-Tech/pf-svc-identidad/internal/sesion/sesiontest") {
			if !isTestPackage(pkg) {
				viols = append(viols, pkg+" importa sesiontest (prohibido en paquetes productivos; sesiontest es SOPORTE DE PRUEBAS, tarea E4-T3 5.2)")
			}
		}
	}

	return viols
}

// isTestPackage retorna true si pkg es un paquete de prueba (sufijo _test).
func isTestPackage(pkg string) bool {
	return len(pkg) > 5 && pkg[len(pkg)-5:] == "_test"
}

// hasPrefix es un ayudante que verifica si s comienza con prefix.
func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

// hasAnyPrefix verifica si s comienza con cualquiera de los prefijos en list.
func hasAnyPrefix(s string, list []string) bool {
	for _, prefix := range list {
		if hasPrefix(s, prefix) {
			return true
		}
	}
	return false
}
