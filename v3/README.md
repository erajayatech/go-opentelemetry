# OpenTelemetry v3

Module: `github.com/erajayatech/go-opentelemetry/v3` (package `otelutil`). Go 1.25+.
Implementasi generic dari `go-quote master` **84cfaf9c0f3266e3aa9cf3786dec530ed5b4ad34**, `utils/otelutil/{provider,span,http,gorm,redis}.go`.
Module v1/v2 tetap terpisah dan tidak diubah. Baseline release: `v3.0.0-beta.1`.
Perubahan ini menyiapkan `v3.0.0-beta.2`; **beta.2 belum dirilis**.

## Instalasi release

Pin release yang tersedia, bukan `@latest` yang bisa memilih major lain:

```sh
go get github.com/erajayatech/go-opentelemetry/v3@v3.0.0-beta.1
```

Setelah beta.2 benar-benar dipublikasikan, pin `@v3.0.0-beta.2` dan hapus local
replace: `go mod edit -dropreplace=github.com/erajayatech/go-opentelemetry/v3`.
Jangan menjalankan perintah upgrade beta.2 sebelum tag tersedia.

## Instalasi lokal dan startup

Di service pilot, gunakan sibling checkout:

```sh
go mod edit -require=github.com/erajayatech/go-opentelemetry/v3@v3.0.0-beta.1
go mod edit -replace=github.com/erajayatech/go-opentelemetry/v3=../go-opentelemetry/v3
go mod tidy
```

Local replace menguji source checkout, **bukan byte release**. Worktree bernama
`go-opentelemetry-beta2` memerlukan replace `../go-opentelemetry-beta2/v3`.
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

| Environment | Kontrak v3 beta.2 |
| --- | --- |
| `APP_NAME`, `APP_VERSION`, `MODE` | resource `service.name`, `service.version`, `environment`; nilai kosong diterima |
| `OTEL_EXPORTER` | `jaeger` (OTLP gRPC), `datadog` (OTLP gRPC/HTTP), kosong = sengaja tanpa exporter; tidak dikenal = warning + tanpa exporter |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | gRPC: `host:port`; HTTP: `http(s)://host:port` atau `host:port`, tanpa path |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | Datadog: `http/protobuf` memilih HTTP; `grpc`/kosong memilih gRPC. Jaeger hanya `grpc`/kosong |
| `OTEL_EXPORTER_OTLP_INSECURE` | `true`/`false` case-insensitive atau kosong; gRPC default TLS, `true` memilih plaintext. Tidak menebak endpoint private |
| `DD_API_KEY` | header Datadog opsional (agent lokal bisa tanpa key); tidak divalidasi sebagai secret; jangan dicatat di log/attribute |
| `OTEL_SAMPLE_RATE` | 0..1, default 1; invalid/out-of-range/non-finite memberi warning lalu kembali 1; ParentBased mengikuti keputusan parent |

HTTP memakai TLS default, `http://` secara eksplisit memilih plaintext. Wrapper memilih TLS HTTP melalui scheme; hindari env SDK lain yang bisa mengoverride transport. Endpoint dengan custom path tidak didukung wrapper ini. Transport/exporter menggunakan batching, compression, retry bawaan SDK, bukan retry bisnis.
**Tanpa exporter bukan noop total**: provider tetap membuat/record span sesuai sampling, hanya tidak mengirimnya.

## Quickstart tanpa collector atau secret

Dari direktori `v3`:

```sh
APP_NAME=demo APP_VERSION=local MODE=dev OTEL_EXPORTER= OTEL_SAMPLE_RATE=1 go run ./examples/quickstart
```

Program membuat satu span sintetis lalu shutdown dengan timeout. Untuk mencoba ekspor lokal, set
`OTEL_EXPORTER=jaeger OTEL_EXPORTER_OTLP_ENDPOINT=127.0.0.1:4317 OTEL_EXPORTER_OTLP_INSECURE=true`
dan jalankan collector OTLP gRPC milik sendiri. Tidak perlu kredensial production.

## Fallback konfigurasi dan operasional

Config invalid **tidak membuat startup gagal**. Warning memakai package `log` standar Go
(default stderr), bukan logger framework tertentu. Aplikasi boleh mengarahkan output log
standar dengan kebijakan sendiri; library tidak mengganti writer/flags atau error handler global.
Warning memuat nama field dan fallback, **tidak memuat nilai env, endpoint, API key atau raw SDK error**.

- Exporter/protocol/flag TLS/endpoint invalid: warning, ekspor disabled, aplikasi tetap lanjut.
  Tidak menebak alamat collector, tidak fallback ke plaintext, tidak memakai backend lain.
- Endpoint aktif harus host:port valid (1..65535), HTTP boleh scheme http/https;
  userinfo, path (termasuk trailing slash), query dan fragment (termasuk delimiter `#` kosong) ditolak. Scheme HTTP case-insensitive (`HTTP://` / `HTTPS://` diterima); validator dan builder memakai parser authority/scheme yang sama, tanpa meneruskan URL mentah sebagai host SDK. Tanpa scheme tetap TLS. Endpoint kosong saat
  exporter aktif juga warning + disabled, bukan otomatis kirim ke localhost.
- Sampling invalid termasuk NaN/Inf: warning + default **1/100%** seperti beta.1.
  Ini menjaga behavior lama, bukan batas biaya: bisa meningkatkan volume tracing. ParentBased tetap berlaku.
- Exporter kosong berarti sengaja disabled dan tidak memberi warning; endpoint tak terpakai diabaikan.
- Kegagalan inisialisasi exporter SDK: warning generik + disabled, tanpa mencetak SDK error yang mungkin sensitif.
- Tidak ada reconnect konfigurasi otomatis. Perbaiki env dan restart provider melalui lifecycle aplikasi.
  Perhatikan warning startup dan buat alert telemetry volume/drop/export error; jangan menganggap aplikasi sehat berarti tracing terkirim.

`ValidateConfigFromEnv() error` adalah preflight opsional tanpa network/mutasi global untuk CI/config checks;
constructor tidak mengubah error validasi menjadi error startup. Signature constructor dan resource/global
provider/propagator tetap. Error build resource masih dapat dikembalikan (bukan invalid env di atas).
Env SDK OTLP lain tetap dapat berpengaruh; uji konfigurasi deployment sebenarnya, jangan log semua env.
SDK/dependency dapat menulis log sendiri (misalnya endpoint pada diagnostik parsing gRPC);
jaminan value-free di atas berlaku untuk warning config library ini, bukan semua log SDK.
Library sengaja tidak mengambil alih logger/error handler SDK global.

## Migrasi beta.1 → beta.2

- **Perubahan signature yang disengaja saat prerelease:** `SetupGORMTracing(*gorm.DB, string, string)`
  kini mengembalikan `error`. Pemanggilan statement lama tetap compile, tetapi mengabaikan error.
  Ubah typed function/interface/adapter dari `func(*gorm.DB,string,string)` ke versi `... error` dan
  tangani error startup sebagai warning. Tidak ada wrapper public tambahan khusus kompatibilitas.
- `RecordHTTPSuccess` tetap signature lama, tetapi merekam response, bukan memaksa OK:
  client 4xx/5xx (status >=400) menjadi Error, 1xx/2xx/3xx tetap Unset. Error sebelumnya tidak
  ditimpa OK. Dashboard/query yang memfilter status OK perlu diperbarui. Tidak mengubah response,
  retry, timeout atau keputusan business error caller.
- Tambahkan `InjectHTTPContext(req)` hanya pada tujuan trusted dan pilih salah satu pemilik
  span client: manual helper atau otelhttp, bukan keduanya.
- Config typo sekarang terlihat lewat warning; config transport yang dahulu diabaikan/difallback SDK
  kini dapat menonaktifkan ekspor. Pastikan endpoint, protocol dan TLS valid sebelum upgrade.
- Parent GORM dipulihkan setelah operasi; wrapped not-found tidak lagi dihitung failure tracing.
  Tidak ada perubahan DB error asli, transaksi atau idempotency.
- Service quote/shipping/review belum dimigrasikan di perubahan library ini. Regression compile
  memakai consumer fixture, bukan klaim seluruh build service tersebut lulus.

## Data yang direkam / privacy

Library tidak membaca `.env`, body HTTP, semua header HTTP, seluruh struct bisnis atau hasil query
secara otomatis. Yang direkam/dipropagasikan:

| Sumber | Data |
| --- | --- |
| Resource | APP_NAME, APP_VERSION, MODE |
| Span umum | nama direct caller/explicit name, trace/span ID, parent, timing |
| HTTP manual | method, URL **persis input caller**, nama downstream, status, durasi; error text/event exception |
| GORM | DB system/name, operasi, Statement.SQL.String(), durasi/rows pada success, error text/event exception |
| Redis manual | operation, key **persis input**, DB index, durasi/found/success, error text/event exception |
| Business | arbitrary attributes dan event values yang caller berikan (tipe yang didukung) |
| Propagasi | traceparent/tracestate dan baggage melalui propagator global; injection sendiri tidak menambah attribute span |

**Service tetap bertanggung jawab sanitasi/allowlist**, bukan library. Hapus token, query/userinfo dari URL,
mask/hash ID sensitif dan Redis key, hindari SQL literal/PII serta error message mentah. GORM mencatat SQL
statement bukan interpolasi parameter tambahan, tetapi raw SQL/literal tetap bisa memuat data sensitif.
Callback GORM tidak menawarkan redaction per-query: bila tidak dapat menjamin SQL aman, jangan pasang
instrumentasi ini pada DB tersebut; gunakan instrumentasi tersanitasi milik service. Jangan kirim password,
Authorization, API key, payment/customer data sebagai business attrs/baggage. Batasi baggage ke trust
boundary dan pantau cardinality/retensi collector. Sanitasi warning config tidak berarti payload tracing tersanitasi.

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
Nama, signature dan keys HTTP/Redis/error/business dipertahankan; **status HTTP berubah** seperti dijelaskan di migrasi beta.2.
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
otelutil.InjectHTTPContext(req) // memakai req.Context(), tidak membuat span baru
start := time.Now()
res, err := client.Do(req)
if err != nil { otelutil.RecordHTTPError(span, err); return err }
defer res.Body.Close()
otelutil.RecordHTTPSuccess(span, res.StatusCode, time.Since(start))
```

`safeURL` adalah URL yang sudah disanitasi service (hapus query/token/userinfo), bukan otomatis redacted library.
Helper hanya menginject propagator global: tidak mengirim request, tidak mengubah context, tidak membuat span.
Panggil sebelum `client.Do`, bukan setelah header dikirim. Jangan mutasi request yang sedang dikirim.
Alternatif gunakan `otelhttp.Transport` tanpa `TraceHTTPRequest` manual agar tidak membuat duplicate client span.
`InjectHTTPContext` aman untuk nil request/header, tetapi tidak menghapus header trace/baggage lama pada context kosong; buat request baru untuk tiap tujuan/trust boundary.
Client bawaan mengikuti redirect: batasi redirect ke host trusted atau gunakan CheckRedirect untuk membuang header sensitif.
Custom Go context values tidak menyeberang network. Gunakan baggage hanya untuk allowlist non-secret dan batas trust yang disepakati; jangan menyebar ID checkout lewat baggage secara default.
Untuk goroutine detached: propagate trace/baggage ke context baru lalu copy snapshot business values secara eksplisit; atur timeout/lifecycle sendiri.

## GORM / Redis

`SetupGORMTracing(db, "postgresql", dbName) error` harus dipanggil sekali saat startup sebelum DB dipakai concurrent. Tangani error dengan logger aplikasi; jangan menggagalkan startup bisnis hanya karena telemetry:

```go
if err := otelutil.SetupGORMTracing(db, "postgresql", dbName); err != nil {
    log.Printf("GORM tracing unavailable: %v", err)
}
```

Nil/uninitialized DB dan callback duplikat menghasilkan error; duplicate diperiksa sebelum mutasi. Error Register GORM dibungkus dengan nama callback. Karena GORM menambah callback sebelum compile (bahkan saat gagal), setup menghapus callback gagal lalu seluruh callback telemetry yang sudah dipasang, dalam urutan terbalik; Remove juga mengompilasi ulang processor bisnis. Konflik ordering pada GORM v1.31.1 diuji dengan SQLite nyata: callback bisnis, CRUD, commit/rollback, serta operasi concurrent setelah setup gagal tetap berjalan tanpa telemetry parsial. Error rollback, bila ada, digabung sebagai `rollback callback ...`: kondisi itu bukan fallback aman yang terjamin; aplikasi harus mengisolasi/memulihkan DB sebelum menggunakannya. Setup/rollback bukan transaksi terhadap registrasi plugin concurrent; seluruh registrasi harus selesai sebelum traffic dimulai. Retry hanya setelah penyebab konflik diatasi, bukan retry loop buta. Query tetap memakai `db.WithContext(ctx)` / transaksi existing `tx.WithContext(ctx)`.
Callback merestore context parent dan membersihkan state setelah End (termasuk error); nested callback pada statement yang sama memakai stack. Statement harus tetap dimiliki operasi sendiri, bukan dipakai concurrent. `errors.Is(err, gorm.ErrRecordNotFound)` termasuk wrapped not-found diperlakukan bukan failure telemetry; error DB asli tidak diubah.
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
- Nil error pada helper error masih panic seperti beta.1; panggil hanya bila `err != nil`.
- Callback GORM hanya mengamati operasi, bukan jaminan hasil commit transaksi. Error/rows/status bisnis tidak diubah.
- Warning tidak menjamin delivery: collector unreachable bisa baru gagal saat export asinkron. Pantau SDK error handler/collector dan warning startup; constructor bukan healthcheck collector.
- V3 tidak membawa env/constructor/exporter API v2 (New Relic, multi-exporter, dll). Migrasi dari v2 perlu env baru, bukan sekadar import rename.

## Verifikasi lokal

Dari direktori `v3`: `go test -count=1 -cover ./...`, `go test -race -count=1 ./...`, `go vet ./...`, `gofmt -l *.go`.
Tes menguji caller/parenting, late attrs, business event/error, HTTP/Redis, callback GORM, sampling, resource, W3C baggage, serta OTLP wire ke server HTTP/gRPC lokal (bukan collector production/end-to-end).
Lihat juga panduan pilot di `go-shipping/OTEL_V3_PILOT.md` untuk cakupan dan batas pengujian service.
