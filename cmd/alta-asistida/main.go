// Command alta-asistida da el primer acceso a un usuario de Cognito con un
// administrador presente (DEC-188 #3, temporal hasta DEC-076). Fija la
// contraseña que el usuario escribe sin eco, le muestra el secreto TOTP y la URI
// otpauth:// para su app autenticadora, verifica el primer código y revoca la
// sesión que resulta.
//
// Uso (con credenciales de AWS de un administrador en el entorno):
//
//	IDENTIDAD_IDP=cognito IDENTIDAD_COGNITO_USER_POOL_ID=… IDENTIDAD_COGNITO_CLIENT_ID=… \
//	IDENTIDAD_COGNITO_REGION=us-east-1 IDENTIDAD_COGNITO_TIMEOUT=10s \
//	go run ./cmd/alta-asistida <usuario>
//
// No imprime contraseñas ni tokens. El secreto TOTP solo sale en la terminal.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"golang.org/x/term"

	"github.com/AI27-Tech/pf-svc-identidad/idpconfig"
	"github.com/AI27-Tech/pf-svc-identidad/internal/idp/cognito"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "alta-asistida:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 || args[0] == "" {
		return errors.New("uso: alta-asistida <usuario>")
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("se necesita una terminal: la contraseña se escribe sin eco y no se acepta por tubería")
	}
	cfg, err := idpconfig.Cargar(os.LookupEnv, os.ReadFile)
	if err != nil {
		return err
	}
	if cfg.Seleccion != idpconfig.Cognito {
		return errors.New("la herramienta es solo para Cognito: define IDENTIDAD_IDP=cognito")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	usuario := args[0]
	fmt.Printf("Primer acceso de %s. El usuario debe estar presente.\n", usuario)
	if err := cognito.AltaAsistida(ctx, cfg.Cognito, usuario, &terminal{in: bufio.NewReader(os.Stdin)}); err != nil {
		return err
	}
	fmt.Printf("Listo: %s ya puede iniciar sesión con su contraseña y el código de su app.\n", usuario)
	return nil
}

// terminal es la Interaccion con la persona presente.
type terminal struct{ in *bufio.Reader }

func (t *terminal) ContrasenaNueva() (string, error) {
	p1, err := leerSinEco("Contraseña nueva del usuario: ")
	if err != nil {
		return "", err
	}
	p2, err := leerSinEco("Repítela: ")
	if err != nil {
		return "", err
	}
	if p1 != p2 {
		return "", errors.New("las contraseñas no coinciden; vuelve a correr la herramienta")
	}
	return p1, nil
}

func (t *terminal) MostrarTOTP(secreto, uri string) error {
	fmt.Println()
	fmt.Println("Da de alta esta cuenta en la app autenticadora del usuario.")
	fmt.Println("Escanea un QR generado con esta URI, o captura el secreto a mano:")
	fmt.Println("  URI:     ", uri)
	fmt.Println("  Secreto: ", secreto)
	fmt.Println("No copies el secreto a ningún otro lado. Tienes unos 3 minutos antes de que la sesión del reto venza.")
	fmt.Println()
	return nil
}

func (t *terminal) CodigoTOTP() (string, error) {
	fmt.Print("Código de 6 dígitos que muestra la app: ")
	linea, err := t.in.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("leer el código: %w", err)
	}
	return strings.TrimSpace(linea), nil
}

func leerSinEco(prompt string) (string, error) {
	fmt.Print(prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return "", fmt.Errorf("leer la contraseña: %w", err)
	}
	return string(b), nil
}
