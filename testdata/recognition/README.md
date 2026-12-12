# Recognition cases as data

`normalize.yaml` holds the table-driven `Normalize(in, level) == want` cases; the single
harness is `TestRecognitionCases` in `internal/recognition/cases_test.go`. Add a case by
appending an entry to `cases:` (fields in `schema.json`); no Go change needed. The harness
rejects unknown fields, unknown levels and duplicate names.
