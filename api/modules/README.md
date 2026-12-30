# Module specs

`make new-module NAME=<name>` writes the module's part of the OpenAPI spec here, as
`<name>.yaml`. When the API starts, it adds each section of every file to
`api/openapi.yaml` at the matching `new-module:` marker; `api.Spec` and
`/docs/openapi.yaml` are the merged result, and `go run ./cmd/openapi` prints it.

A file has the same layout and indentation as `api/openapi.yaml`, with only these
sections:

```yaml
tags:
  - name: product
paths:
  /v1/product:
    get: ...
components:
  schemas:
    Product: ...
  responses:
    Product: ...
```

Each module keeps its spec in its own file, so two branches that each add a module
do not conflict.
