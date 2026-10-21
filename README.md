# sefaria_dev

A lean, fast Sefaria server plus a native Android app. **Guiding constraint: KISS.** See `docs/` for the [assessment](docs/ASSESSMENT.md), the [server spec](docs/SERVER_SPEC.md), the [app spec](docs/APP_SPEC.md) and the [roadmap](docs/ROADMAP.md).

## Layout

```
docs/                      specs and roadmap
server/                    Go module "sefaria"
  cmd/sefaria-build        mongodump -> corpus build
  cmd/sefaria-check        invariants + golden refs against a build
  internal/hebrew          gematria, title normalization, niqqud stripping
  internal/catalog         books / schema nodes / shapes / versions (catalog.json)
  internal/ref             ref parser + formatter (testdata/vectors.tsv is shared with the app)
  internal/corpus          reader (mmap) + writer for text.txt/offsets.bin
  internal/api             HTTP handlers
  cmd/sefaria-server       HTTP server
Sefaria/                   Android app (its own git repo, see Sefaria/README.md)
corpus/                    full builds (git-ignored); CURRENT is a symlink to the active build
devdata/corpus/            small dev-subset builds (git-ignored)
```

Everything lives in this folder except the input dump, which stays on the external drive at `/Volumes/KINGSTON/sefaria_data/dump/sefaria` (the builder's default `-dump`). The builder and server default to `../corpus`, so run them from `server/`.

## Commands

```sh
cd server
go test ./...

# dev subset (~90 s, most of it reading texts.bson from USB)
go run ./cmd/sefaria-build -out ../devdata/corpus \
  -books 'Genesis|Exodus|Berakhot|Shulchan Arukh, Orach Chayim|Rashi on Genesis|Pesach Haggadah'
go run ./cmd/sefaria-check -corpus ../devdata/corpus

# full build (~3 min)
go run ./cmd/sefaria-build            # -> ../corpus/<build_id>/
go run ./cmd/sefaria-check

# serve the build corpus/CURRENT points to
go run ./cmd/sefaria-server -addr :8080
curl 'localhost:8080/v1/text/Genesis.1?lang=he,en'
curl 'localhost:8080/v1/resolve?q=Ber%202a:5'
```

API (see SERVER_SPEC §6): `/v1/manifest`, `/v1/toc`, `/v1/books/{title}`, `/v1/text/{ref}?lang=he,en&he=<id>&en=<id>&full=1`, `/v1/resolve?q=`, `/healthz`. Version ids come from `/v1/books/{title}` and are stable only within a build.

Builder flags: `-langs he,en`, `-books 'A|B'`, `-exclude-license CC-BY-NC,Copyright`.

## Build output (`corpus/<build_id>/`)

| File | Content |
|---|---|
| `catalog.json` | books, schema trees with shapes and slot ranges, versions, alt structs |
| `toc.json` | ordered category tree |
| `text.txt` | one segment per line; each version contiguous, in slot order |
| `offsets.bin` | uint32 LE: per version, `slots+1` line offsets relative to the version's base |
| `manifest.json`, `report.md`, `report.json` | build metadata and the validation report |

Look up any slot range with `text.txt[base+off[a] : base+off[b]]`.
