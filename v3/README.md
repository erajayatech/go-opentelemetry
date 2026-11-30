# OpenTelemetry v3

Module: `github.com/erajayatech/go-opentelemetry/v3` (package `otelutil`). Go 1.25+.
Implementasi generic dari `go-quote master` **84cfaf9c0f3266e3aa9cf3786dec530ed5b4ad34**, `utils/otelutil/{provider,span,http,gorm,redis}.go`.
Module v1/v2 tetap terpisah dan tidak diubah. V3 belum dirilis/tag/push.

## Instalasi lokal dan startup

Di service pilot, gunakan sibling checkout:

```sh
go mod edit -require=github.com/erajayatech/go-opentelemetry/v3@v3.0.0
go mod edit -replace=github.com/erajayatech/go-opentelemetry/v3=../go-opentelemetry/v3
go mod tidy
```

`v3.0.0` di sini hanya placeholder local replace, **bukan klaim versi sudah tersedia**.
Setelah release resmi, hapus replace dan pin tag yang benar. Local replace tidak akan bekerja di CI tanpa checkout sibling.

```go
import otelutil "github.com/erajayatech/go-opentelemetry/v3"

// Jalankan sekali sebelum middleware/client mulai melayani request.
tp, err := otelutil.NewTracerProvider(ctx)
if err != nil { return err }
defer func() {
    shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    _ = tp.Shutdown(shutdownCtx) // aplikasi harus melaporkan error shutdown
}()
```

Constructor memasang **global** tracer provider dan propagator W3C TraceContext + Baggage.
Jangan panggil constructor per request. Startup/shutdown dimiliki aplikasi.
`.env` tidak dibaca library: aplikasi bertanggung jawab load environment.

| Environment | Kontrak v3 (sama dengan quote) |
| --- | --- |
| `APP_NAME`, `APP_VERSION`, `MODE` | resource `service.name`, `service.version`, `environment`; nilai kosong diterima |
| `OTEL_EXPORTER` | `jaeger` (OTLP gRPC), `datadog` (OTLP gRPC/HTTP), kosong/tidak dikenal = tanpa exporter |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | gRPC: `host:port`; HTTP: `http(s)://host:port` atau `host:port`, tanpa path |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | Datadog: tepat `http/protobuf` memilih HTTP, lainnya gRPC |
| `OTEL_EXPORTER_OTLP_INSECURE` | gRPC: `true` case-insensitive menonaktifkan TLS; default TLS. Tidak menebak endpoint private |
| `DD_API_KEY` | header Datadog; jangan dicatat di log/attribute |
| `OTEL_SAMPLE_RATE` | 0..1, default 1; invalid/out-of-range kembali 1; ParentBased mengikuti keputusan parent |

HTTP memakai TLS default, `http://` secara eksplisit memilih plaintext. Flag insecure di atas tidak mengubah HTTP. Endpoint dengan custom path tidak didukung wrapper ini. Transport/exporter menggunakan batching, compression, retry bawaan SDK, bukan retry bisnis.
**Tanpa exporter bukan noop total**: provider tetap membuat/record span sesuai sampling, hanya tidak mengirimnya.

## Span dan attribute khusus service

```go
func findShipping(ctx context.Context) error {
    ctx, span := otelutil.RecordSpan(ctx)
    defer span.End()
    // span bernama fully-qualified direct caller, bukan nama wrapper library.
    otelutil.AddBusinessAttribute(span, "shipping.method", "pickup")
    // ... teruskan ctx ke service/repository/client, bukan context.Background().
    return nil
}
```

`RecordSpan(context.Context)` menerima juga `*gin.Context` dan menggunakan `c.Request.Context()`.
`NewSpan(ctx, args ...string)` memakai arg pertama yang tidak kosong atau caller; arg tambahan diabaikan (kompatibilitas quote).
Seperti quote, **NewSpan tidak melakukan unwrap Gin**: berikan `c.Request.Context()` agar parenting tidak bergantung pada `ContextWithFallback`.
Nama instrumentation scope: business `""`, HTTP `http-client`, Redis `redis`, DB `database`.
API HTTP/Redis/error/business dipertahankan dengan nama, signature, keys, status dan event quote.
`AddBusinessEvent` mendukung string/int/int64/float64/bool; tipe lain diabaikan.

### Late attributes

Attribute tidak diwariskan otomatis ke child span. `context.WithValue` juga tidak otomatis menjadi attribute/baggage.
Bila store/ID baru diketahui di service setelah server span dibuat, simpan referensi server span di **context request milik service**, lalu set pada server dan current span sebelum masing-masing `End`:

```go
// Middleware setelah otelgin:
serverSpan := trace.SpanFromContext(c.Request.Context())
// Simpan serverSpan dalam context dengan typed key private milik service.
// Service saat nilainya diketahui:
attrs := []attribute.KeyValue{attribute.String("shipping.store_code", storeCode)}
serverSpan.SetAttributes(attrs...)
trace.SpanFromContext(ctx).SetAttributes(attrs...)
```

Jangan simpan span di global, jangan mengubah ended span, dan jangan pertahankan server span untuk detached/background work.
Untuk state mutable request, sinkronkan akses lintas goroutine; detached work sebaiknya memakai snapshot business values tanpa referensi server span.
Jangan pasang ID high-cardinality pada semua DB/Redis span tanpa kebutuhan yang jelas.

## Context propagation

Inbound Gin: pasang `otelgin.Middleware(APP_NAME)` setelah startup provider, sebelum middleware business/trace ID. Middleware harus extract traceparent/tracestate/baggage.
Outbound HTTP: `TraceHTTPRequest` **hanya membuat span**, tidak mengirim request dan **tidak menginject header**:

```go
ctx, span := otelutil.TraceHTTPRequest(ctx, "inventory", http.MethodGet, safeURL)
defer span.End()
req, err := http.NewRequestWithContext(ctx, http.MethodGet, actualURL, nil)
if err != nil { otelutil.RecordHTTPError(span, err); return err }
// Inject hanya ke downstream trusted. Baggage dapat berisi data sensitif.
otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))
start := time.Now()
res, err := client.Do(req)
if err != nil { otelutil.RecordHTTPError(span, err); return err }
defer res.Body.Close()
otelutil.RecordHTTPSuccess(span, res.StatusCode, time.Since(start))
```

`safeURL` adalah URL yang sudah disanitasi service (hapus query/token/userinfo), bukan otomatis redacted library.
Contoh memakai header injection eksplisit; alternatif gunakan instrumentasi `otelhttp`, jangan membuat duplicate client span.
Custom Go context values tidak menyeberang network. Gunakan baggage hanya untuk allowlist non-secret dan batas trust yang disepakati; jangan menyebar ID checkout lewat baggage secara default.
Untuk goroutine detached: propagate trace/baggage ke context baru lalu copy snapshot business values secara eksplisit; atur timeout/lifecycle sendiri.

## GORM / Redis

`SetupGORMTracing(db, "postgresql", dbName)` harus dipanggil sekali saat startup untuk DB yang dipilih; query menggunakan `db.WithContext(ctx)` / transaksi existing `tx.WithContext(ctx)`.
Callback SELECT/INSERT/UPDATE/DELETE membuat client spans; Raw/Row tidak diinstrumentasi. Fungsi ini tidak membuka transaksi, tidak commit/rollback, dan tidak menambah retry/idempotency.
Redis helper manual: `TraceRedisOperation`, `RecordRedisSuccess`, `RecordRedisError`; caller melakukan operasi dan `End`.

## Migrasi quote minimum

**Checkout tetap di quote**: `checkout.go`, middleware, tests dan context state request bukan milik library generic.
Panggilan `EnrichCheckoutSpan` sengaja tidak ada di v3 `TraceHTTPRequest`. Agar tidak kehilangan enrichment, pertahankan adapter lokal quote:

```go
// Dalam package utils/otelutil milik quote (ganti implementasi generic lama).
var RecordSpan = sharedotel.RecordSpan
var NewSpan = sharedotel.NewSpan
// Gunakan alias fungsi, bukan forwarding wrapper, untuk mempertahankan caller name.
func TraceHTTPRequest(ctx context.Context, service, method, url string) (context.Context, trace.Span) {
    ctx, span := sharedotel.TraceHTTPRequest(ctx, service, method, url)
    EnrichCheckoutSpan(ctx, span) // tetap memakai state checkout lokal
    return ctx, span
}
```

Import `sharedotel "github.com/erajayatech/go-opentelemetry/v3"`; alias juga provider/GORM/Redis/business/error helpers generic sesuai kebutuhan. Jangan meninggalkan definisi fungsi lama dengan nama yang sama. Tidak ada file quote yang diubah dalam pilot ini.

## Risiko/quirks yang sengaja tidak diam-diam diubah

- URL penuh, Redis key, SQL text, error message dan arbitrary business attributes dapat membocorkan data sensitif. SQL placeholders tidak menjamin semua SQL aman (raw/literal tetap bisa sensitif). Service wajib sanitasi/allowlist; helper tidak melakukan redaction.
- `RecordHTTPSuccess` memberi status OK bahkan untuk 4xx/5xx bila caller menggunakannya demikian; nil error pada helper error akan panic. Keduanya kompatibilitas quote, bukan validasi baru.
- GORM callback mengabaikan error registrasi, tidak merestore Statement.Context setelah span berakhir, dan hanya mengecualikan `gorm.ErrRecordNotFound` dengan equality langsung. Reuse statement/nested callback serta wrapped not-found perlu review tersendiri.
- Exporter tidak dikenal dianggap disabled; typo konfigurasi dapat membuat telemetry hilang tanpa error. Sampling invalid kembali 100% dan constructor mengganti global provider/propagator.
- V3 tidak membawa env/constructor/exporter API v2 (New Relic, multi-exporter, dll). Migrasi dari v2 perlu env baru, bukan sekadar import rename.

## Verifikasi lokal

Dari direktori `v3`: `go test -count=1 -cover ./...`, `go test -race -count=1 ./...`, `go vet ./...`, `gofmt -l *.go`.
Tes menguji caller/parenting, late attrs, business event/error, HTTP/Redis, callback GORM, sampling, resource, W3C baggage, serta OTLP wire ke server HTTP/gRPC lokal (bukan collector production/end-to-end).
Lihat juga panduan pilot di `go-shipping/OTEL_V3_PILOT.md` untuk cakupan dan batas pengujian service.
