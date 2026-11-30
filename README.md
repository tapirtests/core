# Tapir Core

## Run the demo

From the project root, start the demo HTTP API and run the example project.

```powershell
docker compose -f test-apis/test-api/compose.yaml up --build -d
cd core
go run ./cmd/tapir run ../test-apis/test-api/tapir.json
```

The console report shows the result of each step, HTTP status codes, and the reason for any failed assertion. To also save the full JSON report, pass an unused output path before the project file.

```powershell
go run ./cmd/tapir run --report report.json ../test-apis/test-api/tapir.json
```

The runner reads declared environment values from the current process. For example, if the project declares `BASE_URL` and uses `{{env.BASE_URL}}` in `baseUrl`, set `$env:BASE_URL` before running Tapir.

Build the binary with `go build ./cmd/tapir` to use its exit codes directly in scripts.

| Code | Meaning |
| --- | --- |
| 0 | Run passed |
| 1 | Run failed an assertion |
| 2 | Usage, validation, execution, or report error |

