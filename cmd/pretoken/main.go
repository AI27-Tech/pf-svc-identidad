// Comando pretoken es el binario de Lambda del trigger de pre-generación de
// token de Cognito (E4-T9). Solo envuelve pretoken.Componer y escribe una línea
// de log en JSON por invocación. Se compila como `bootstrap` para el runtime
// `provided.al2023` (ver README).
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/aws/aws-lambda-go/lambda"

	"github.com/AI27-Tech/pf-svc-identidad/internal/pretoken"
)

func main() {
	lambda.Start(manejador(slog.New(slog.NewJSONHandler(os.Stdout, nil))))
}

// manejador compone los claims y registra triggerSource, resultado, motivo y
// latencia. No registra tokens, atributos del usuario ni su nombre.
func manejador(log *slog.Logger) func(context.Context, pretoken.Evento) (pretoken.Evento, error) {
	return func(ctx context.Context, ev pretoken.Evento) (pretoken.Evento, error) {
		inicio := time.Now()
		out, err := pretoken.Componer(ev)
		attrs := []any{
			"triggerSource", ev.TriggerSource,
			"latencia_ms", float64(time.Since(inicio).Microseconds()) / 1000,
		}
		if err != nil {
			log.WarnContext(ctx, "pretoken", append(attrs, "resultado", "rechazado", "motivo", err.Error())...)
			return out, err
		}
		log.InfoContext(ctx, "pretoken", append(attrs, "resultado", "emitido")...)
		return out, nil
	}
}
