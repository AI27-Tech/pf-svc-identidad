package cognito

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// Mismo histograma que el adaptador de Keycloak (kc/telemetry.go), con
// `dependencia=cognito`: el tablero de latencia del IdP no cambia de nombre al
// cambiar de proveedor.
const (
	nombreInstrumento = "ai27_idp_duracion_segundos"
	nombreMeter       = "pf-svc-identidad/internal/idp/internal/cognito"
)

// telemetria agrupa el histograma y el tracer. Un histograma nil no registra
// nada: la telemetría nunca altera el resultado de la operación.
type telemetria struct {
	duracion metric.Float64Histogram
	tracer   trace.Tracer
}

func nuevaTelemetria(mp metric.MeterProvider) *telemetria {
	if mp == nil {
		mp = otel.GetMeterProvider()
	}
	hist, err := mp.Meter(nombreMeter).Float64Histogram(
		nombreInstrumento,
		metric.WithUnit("s"),
		metric.WithDescription("Latencia de las llamadas del adaptador de identidad al IdP, por operación y resultado"),
	)
	if err != nil {
		hist = nil // la observabilidad no puede tumbar la autenticación
	}
	return &telemetria{duracion: hist, tracer: otel.GetTracerProvider().Tracer(nombreMeter)}
}

// iniciarSpan abre el span cliente `idp.cognito.<operacion>`.
func (t *telemetria) iniciarSpan(ctx context.Context, op string) (context.Context, trace.Span) {
	return t.tracer.Start(ctx, "idp.cognito."+op, trace.WithSpanKind(trace.SpanKindClient))
}

// record registra una medición por llamada y cierra el span con los mismos
// atributos. Nunca lleva usuario, sesion_id, tokens ni contraseña.
func (t *telemetria) record(ctx context.Context, span trace.Span, op string, cat categoria, c causa, inicio time.Time) {
	atributos := []attribute.KeyValue{
		attribute.String("dependencia", "cognito"),
		attribute.String("operacion", op),
		attribute.String("resultado", resultadoDe(cat)),
	}
	if cat == proveedorNoDisponible && c != causaNinguna {
		atributos = append(atributos, attribute.String("causa", string(c)))
	}
	if t.duracion != nil {
		t.duracion.Record(ctx, time.Since(inicio).Seconds(), metric.WithAttributes(atributos...))
	}
	span.SetAttributes(atributos...)
	span.End()
}

// resultadoDe usa los mismos valores que kc: la cancelación es `otro`, nunca
// `proveedor_no_disponible`. Las dos categorías permanentes de la
// administración (`conflicto` y `usuario_no_encontrado`, DEC-192 #1) aparecen
// con su propio valor: el tablero distingue una caída de Cognito de un rechazo
// que no converge al reintentar.
func resultadoDe(cat categoria) string {
	if cat == cancelado {
		return "otro"
	}
	return string(cat)
}
