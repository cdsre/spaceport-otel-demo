// Package telemetry sets up the OpenTelemetry SDK and names the spaceport attributes.
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"regexp"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

const scope = "spaceport"

func Tracer() trace.Tracer { return otel.Tracer(scope) }
func Meter() metric.Meter  { return otel.Meter(scope) }

// Setup installs global providers that export over OTLP, configured by the standard OTEL_* variables.
// The returned function flushes and stops them.
func Setup(ctx context.Context, service, instance, version string, extra ...attribute.KeyValue) (func(context.Context) error, error) {
	attrs := append([]attribute.KeyValue{
		semconv.ServiceName(service),
		semconv.ServiceNamespace("spaceport"),
		semconv.ServiceInstanceID(instance),
		semconv.ServiceVersion(version),
	}, extra...)
	if id := containerID(); id != "" {
		attrs = append(attrs, semconv.ContainerID(id))
	}
	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(), resource.WithHost(), resource.WithProcessRuntimeName(),
		resource.WithProcessRuntimeVersion(), resource.WithFromEnv(), resource.WithAttributes(attrs...))
	if err != nil {
		return nil, err
	}
	te, err := otlptracegrpc.New(ctx)
	if err != nil {
		return nil, err
	}
	me, err := otlpmetricgrpc.New(ctx)
	if err != nil {
		return nil, err
	}
	le, err := otlploggrpc.New(ctx)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(te))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me)))
	lp := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(le)))
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	slog.SetDefault(slog.New(slog.NewMultiHandler(
		slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}),
		otelslog.NewHandler(scope, otelslog.WithLoggerProvider(lp)),
	)))
	return func(ctx context.Context) error {
		return errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx), lp.Shutdown(ctx))
	}, nil
}

var containerPath = regexp.MustCompile(`/containers/([0-9a-f]{64})/`)

// containerID reads mountinfo because cgroup v2 hides the ID from /proc/self/cgroup.
func containerID() string {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	if m := containerPath.FindSubmatch(raw); m != nil {
		return string(m[1])
	}
	return ""
}
