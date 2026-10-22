# sefaria_dev

A lean, fast server for Sefaria's library, and the data it serves to a native Android app (the app is a separate repo, `../sefaria_app`). Guiding rule: **KISS**.

Docs:
- [Server spec](docs/SERVER_SPEC.md): refs, the build format, the builder, the HTTP API, search, library files.
- [App spec](docs/APP_SPEC.md): the Android app as built.
- [Roadmap](docs/ROADMAP.md): what's done, what's next, risks.

## Layout

```
docs/                      specs and roadmap
server/                    Go module "sefaria"
  cmd/sefaria-build        mongodump -> build, in steps (corpus, calendar, lexicon, index, library, check)
  cmd/sefaria-server       HTTP server
  internal/ref             ref parser and formatter (testdata/vectors.tsv is shared with the app)
  internal/catalog         books, schema nodes, shapes, versions (catalog.json)
  internal/corpus          build reader (mmap) and writer for text.txt / offsets.bin
  internal/hebrew          gematria, title normalisation, niqqud stripping
  internal/links           link records (links.bin)
  internal/search          normaliser, forms table, matcher, ranking, FTS5 index
  internal/calendar        learning schedules
  internal/bookfile        the app's library files (book, index, links, forms)
  internal/api             HTTP handlers (testdata/toc_schema.sql is shared with the app)
corpus/                    full builds (git-ignored); CURRENT is a symlink to the active build
devdata/corpus/            small dev builds (git-ignored)
```

The dump stays on the external drive at `/Volumes/KINGSTON/sefaria_data/dump/sefaria` (the builder's default `-dump`). The builder and the server default to `../corpus`, so run them from `server/`.

## Commands

```sh
cd server
go test ./...

# dev subset (~90 s, mostly reading texts.bson from USB)
go run ./cmd/sefaria-build -out ../devdata/corpus \
  -books 'Genesis|Exodus|Berakhot|Shulchan Arukh, Orach Chayim|Rashi on Genesis|Pesach Haggadah'

# full build (~25 min); CURRENT moves to it when every step, the check included, passes
go run ./cmd/sefaria-build                       # -> ../corpus/<build_id>/
go run ./cmd/sefaria-build -steps index,check    # re-run steps on CURRENT (or -build <dir>)

# serve the build CURRENT points to
go run ./cmd/sefaria-server -addr :8080          # -tls-cert/-tls-key for HTTPS, -rate-limit 0 for load tests
curl 'localhost:8080/v1/text/Genesis.1?lang=he,en'
curl 'localhost:8080/v1/resolve?q=Ber%202a:5'

# the search test set on a full build
SEFARIA_CORPUS=$PWD/../corpus go test ./internal/api -run TestQueries
```

Builder flags: `-langs he,en`, `-books 'A|B'`, `-exclude-license CC-BY-NC,Copyright`, `-steps`, `-build`, `-dict`.

## API

`/v1/manifest`, `/v1/toc`, `/v1/toc.sqlite`, `/v1/books/{title}`, `/v1/text/{ref}?lang=he,en&he=<id>&en=<id>&full=1`, `/v1/links/{ref}?with_text=1&book=`, `/v1/resolve?q=`, `/v1/complete?q=`, `/v1/search?q=&book=&category=`, `/v1/calendar?date=&diaspora=&custom=`, `/v1/library`, `/v1/library/{file}`, `/healthz`. Details in SERVER_SPEC §6. Version ids come from `/v1/books/{title}` and are stable only within a build.

## Build output (`corpus/<build_id>/`)

| File | Content |
|---|---|
| `catalog.json` | Books, schema trees with shapes and slot ranges, versions, alt structs |
| `toc.json` | Ordered category tree |
| `text.txt` | One segment per line; each version contiguous, in slot order |
| `offsets.bin` | uint32 LE: per version, `slots+1` line offsets from the version's base |
| `links.bin` | Link records, both directions |
| `calendar.json` | Learning schedules |
| `hebrew_forms.tsv` | Hebrew word forms for search |
| `search.sqlite` | Full-text index (FTS5) |
| `library/` | The app's offline files and their `manifest.json` |
| `manifest.json`, `report.md`, `report.json` | Build metadata and the validation report |

Any slot range is one slice: `text.txt[base+off[a] : base+off[b]]`.
