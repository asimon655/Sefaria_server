# Server Specification — v1

_Status: draft for review. Companion docs: [ASSESSMENT.md](ASSESSMENT.md), [APP_SPEC.md](APP_SPEC.md), [ROADMAP.md](ROADMAP.md)._

## 0. Guiding constraint: KISS
Choose the simplest design that meets the targets, and add complexity only when a measurement shows it's needed. In practice:
- Use plain, inspectable files (`head`/`tail`/`grep` work on them) and one JSON catalog. No custom binary formats beyond a flat offsets array.
- Use the standard library first (`net/http`, `encoding/json`). The only third-party dependency is a BSON reader for the builder.
- Run one process with no hot reload, no caches inside the server (the OS page cache is enough), and no background jobs.
- Each feature is added in the phase that needs it (links, search, packs), not before.

## 1. Goals and non-goals

**Goals**
- Serve Sefaria's library (structure, Hebrew and English texts, links, search, calendars) to a native Android app.
- **Fast:** p99 server time under 5 ms for a chapter or daf on a warm page cache.
- **Lean:** a single static Go binary, read-only data files that are `mmap`ed, under 200 MB RSS (page cache excluded), cold start under 1 s, and a 2 vCPU / 4 GB VPS is enough.
- **Stateless and cacheable:** every response is a pure function of `(build_id, request)`, so it's CDN-friendly.
- **Reproducible data:** one command turns a Sefaria Mongo dump into a validated corpus build.

**Non-goals (v1)**
- User accounts, source sheets, sync, or writes of any kind. User data lives on the device (see APP_SPEC §7).
- Editing texts, or full feature parity with sefaria.org (topics, manuscripts, webpages, and so on).

## 2. System overview

```
 Mongo dump (bson) ──► sefaria-build ──► corpus/<build_id>/ ──► sefaria-server ──► HTTP/2 JSON ──► App
   index, texts,        (offline,          (immutable,           (mmap, stateless)
   links, category,      ~minutes)          versioned)
   term, calendars                          + library/*.sfb ──── CDN or server ──► App (offline)
```

A single Go module `sefaria/server` with two commands and shared packages:

| Path | Role |
|---|---|
| `cmd/sefaria-build` | dump → everything the server serves, in steps: corpus (§5), calendar (§6.7), lexicon (§6.6a), index (§6.6), library (§7a), check (§9). `-steps` re-runs some of them on an existing build (`-build`, default `CURRENT`); `CURRENT` moves to a new build only when every step has passed |
| `cmd/sefaria-server` | HTTP server (§6) |
| `internal/ref` | **the** ref parser and formatter (§3). It is used by the builder, the server and the tests |
| `internal/catalog` | book, schema and version model (catalog.json) |
| `internal/corpus` | read-only access to a build (catalog + mmap of text and offsets) |
| `internal/api` | handlers, JSON writers and errors |

Retire `kv/`, `data_index/`, `data_map/`, `gen.go` and the Python scripts once the new builder passes validation. Keep them on a branch for reference.

## 3. Reference (ref) model

Every component speaks refs, so this is the most important part of the spec.

### 3.1 Concepts
- **Book (Index):** a work, identified by its primary English title (`Genesis`, `Shulchan Arukh, Orach Chayim`, `Rashi on Genesis`).
- **Schema node:** either a **complex node** (named children, for example `Introduction`, `Part One`) or a **jagged-array node** (numbered levels with `addressTypes` and `sectionNames`, for example `["Perek","Pasuk"]`). A node with `default: true` has no name in refs.
- **Segment:** a leaf string, the smallest addressable unit (a verse, a Talmud line, a se'if).
- **Section:** the level directly above segments (a chapter, a daf amud). This is the unit of paging.
- **Slot index:** every segment position in a book gets a dense integer `0..N-1` in canonical order (§4.2). *All ranges are resolved in slot space.*

### 3.2 Address types
| Address type | URL form | Hebrew form | Index → label |
|---|---|---|---|
| `Integer`, `Perek`, `Pasuk`, `Mishnah`, `Halakhah`, `Siman`, `Seif`, `SeifKatan`, `Volume`, `Section` | `1`, `2`, ... | gematria `א`, `ב`, ... `טו`, `טז` | `i+1` |
| `Talmud` | `2a`, `2b` | `ב.` / `ב:` (display: `ב ע״א`) | `i/2+1` + `a`/`b` (index 2 → `2a`) |

The builder **must fail** on any address type that isn't in this table. New types are added explicitly, together with tests.

**Numbering offsets.** A few books (Zohar, Sulam on Zohar, Talmud Eser HaSefirot) number paragraphs continuously across chapters, recorded in the dump as `index_offsets_by_depth`. A jagged node can carry `offsets: {top, sub}`: index `i` at level 0 is labeled `i+1+top`, and index `i` at level 1 inside top-level section `t` is labeled `i+1+sub[t]` (so `Zohar, Introduction 2:4` is the first paragraph of chapter 2). Parsing subtracts the offset and formatting adds it; `first` in `/v1/text` is the displayed number. Deeper levels don't occur in the library.

### 3.3 Ref grammar

**URL / canonical form.** Used in API paths, cache keys, deep links and storage.
```
ref      := book ( ",_" node )* ( "." section )* ( "-" end )?
book     := title with spaces → "_"            e.g. Shulchan_Arukh,_Orach_Chayim
node     := complex-node title, "_" for spaces  (omitted for default nodes)
section  := integer | daf                       e.g. 1, 31, 2a
end      := section ( "." section )*            right-aligned abbreviation:
            Genesis.1.1-5      = Genesis.1.1 .. Genesis.1.5
            Genesis.1.30-2.3   = Genesis.1.30 .. Genesis.2.3
            Berakhot.2a.5-3b.2
```

**Human form (input and display).** This is Sefaria's normal form, also used in `links`: `Genesis 1:1-5`, `Berakhot 2a:3`, `Shulchan Arukh, Orach Chayim 75:2`, `Pesach Haggadah, Kadesh 2`.

**Hebrew form (input and display).** `בראשית א:א`, `ברכות ב.`, `ברכות ב ע״א ג`, `שולחן ערוך, אורח חיים עה:ב`.

**Parsing rules**
1. Match the longest known title prefix (English or Hebrew, primary or alternate, plus `term` titles), case- and whitespace-insensitive, treating `_` as a space.
2. Descend complex nodes by title. Skip default nodes.
3. Parse the remaining sections according to the node's address types (`:`, `.` and spaces are all accepted as separators on input).
4. Validate against the book's shape. A ref that is well-formed but out of range returns `ref_out_of_range`.
5. The output is a `Ref{book, nodePath, sections[], toSections[]}`, which resolves to a `[slotStart, slotEnd)` interval.

The parser ships with a **test-vector file** (`internal/ref/testdata/vectors.tsv`: input → canonical → human → Hebrew → slot range). The Kotlin client uses the same file in its unit tests so both implementations agree.

## 4. Corpus build format (on disk)

```
corpus/
  CURRENT                   text file holding the active build id (exFAT has no symlinks)
  <build_id>/
    manifest.json           build id, dump date, counts, default-version policy
    catalog.json            every book: titles, alt titles, categories, schema tree with shapes
                            and slot ranges, alt structs, versions (+ their offsets location)
    toc.json                ordered category tree
    text.txt                every segment of every version, one per line (newlines inside a
                            segment become <br>), versions contiguous, slots in canonical order
    offsets.bin             little-endian uint32 per (version, slot) + 1: byte offset of each
                            line relative to the version's base in text.txt
    report.md / report.json validation report
    links.bin               link records, both directions (Phase 4)
    library/                library files + manifest.json (library step, §7a)
    search.sqlite           full-text index (index step, §6.6)
    calendar.json           learning schedules (calendar step, §6.7)
```

### 4.1 Text encoding
Each segment is one line of `text.txt`, and empty slots are empty lines. A version's slots are contiguous, so any slot range `[a,b)` of version `v` is the single slice `text.txt[base(v)+off(v,a) : base(v)+off(v,b)]`. Splitting it on `\n` gives the segments. The server JSON-escapes these lines while writing the response, which is cheap. The ranges are computed in slot space, so cross-book or cross-version ranges are impossible.

**Text normalisation at build:** strip `\r`; turn `\n` into `<br>`; trim; keep HTML; log the tag census in the report.

### 4.2 Slot layout
- Slot order is a depth-first traversal of the schema: complex children in schema order, and jagged arrays in index order.
- The jagged-array shape is the **union across all versions** of that book. At each level the length is the maximum over versions. As a result, **slot `i` means the same ref in Hebrew and English**, so bilingual alignment is free.
- Positional gaps (empty strings or nulls in Mongo jagged arrays) stay as empty slots, which keeps numbering correct (for example, a section with segment 7 missing).

### 4.3 Sizes (estimate)
About 3.8 M Hebrew segments today. Adding English versions roughly doubles it to triple it. Offsets are 4 B × slots × versions, so tens of MB. `text.txt` is about 3–6 GB on disk. With mmap, only the hot pages are resident.

## 5. Builder (`sefaria-build`)

Input: a `mongodump` directory. Output: `corpus/<build_id>/`, where `build_id = <dump date>-<short hash of inputs+builder version>`.

Pipeline:
1. **Index and terms.** Load `index.bson`, `category.bson` and `term.bson`. Skip `_unlisted`. Build the node trees, the title tables (primary and alternate, en and he), `dependence` and `base_text_titles` (commentary relations), `alt_structs`, authors, composition dates, and descriptions. Apply hardcoded fix-ups (for example `Brazenness`) in a single `fixups.go`, with a comment explaining each one.
2. **Shapes (pass 1 over `texts.bson`).** For each `(book, lang, versionTitle)`, walk the `chapter` tree **together with the schema** (the `simpler_proposal.py` approach). Record shapes and segment counts, and compute union shapes and slot layouts.
3. **Version selection.** For each `(book, lang)`, pick the default version: highest `priority`, then `isPrimary`, then most non-empty segments, then `versionTitle` alphabetically. Record the decision in `manifest.json`. Every version is kept and served. The app can choose.
4. **Text (pass 2).** Write normalised segments into `text.txt` (one per line) and `offsets.bin`: line breaks as `<br>`, footnotes removed (§6.3.1).
5. **TOC.** Build the ordered tree from `category.bson` and each index's `order` and categories, with en/he names and short descriptions. This replaces the app's bundled 7.4 MB `tableofcontent.json`.
6. **Links.** Stream `links.bson` (`refs[2]`, `type`, `generated_by`, `auto`). Parse both refs with `internal/ref` into slot intervals, and store each link in both directions with a type byte. Unresolved refs go to the report, never silently into the data.
7. **Calendars** (§6.7): the calendar step needs only the dump and the build's catalog, and takes seconds.
8. **Search index** (§6.6), **Hebrew forms table** (the `lexicon` step, §6.6a) and **library files** with their index files (§7a).
9. **Validation report** (`report.json` + `report.md`): counts per stage, unknown address types (fatal), unresolved link refs, titles with duplicates, empty books, HTML tag census, version-selection table, and the results of the golden refs (§9).

Builder budget: under 30 minutes on a laptop, streaming with bounded memory (no `decode_all`).

## 6. HTTP API (v1)

### 6.1 Conventions
- Base path `/v1`. Read-only `GET`. Responses are `application/json; charset=utf-8`.
- Go `net/http`. HTTPS offers HTTP/2 (negotiated by ALPN, which the app's OkHttp asks for) and HTTP/1.1; plain HTTP, as in local dev, is HTTP/1.1 only (no h2c). TLS terminates at Caddy, which speaks HTTP/2 (and HTTP/3) to the app and HTTP/1.1 to the server, or at the server itself with `-tls-cert` and `-tls-key`. Tests: `TestTLSServesHTTP2` (server) and `Http2Test` (the app's client).
- **Caching:** `ETag: "<build_id>"` (plus a variant suffix where relevant), `Cache-Control: public, max-age=86400, stale-while-revalidate=604800`. `If-None-Match` returns `304`. Packs and immutable assets are served under `/v1/b/<build_id>/...` with `max-age=31536000, immutable`.
- **Compression:** gzip (fast level) for responses larger than 1 KB. Add precompression only if profiling shows it's needed.
- **Errors:** an HTTP status plus a body
  ```json
  {"error": {"code": "ref_not_found", "message": "Unknown title 'Genesiss'", "suggestions": ["Genesis"]}}
  ```
  Codes: `bad_ref` (400), `ref_not_found` (404), `ref_out_of_range` (404), `version_not_found` (404), `bad_param` (400), `internal` (500).
- Every response carries `X-Build-Id`.

### 6.2 Endpoints

| Method & path | Purpose |
|---|---|
| `GET /v1/manifest` | `{build_id, built_at, dump_date, format, counts, min_app_version}` |
| `GET /v1/toc` | Ordered category tree (§6.3.2) |
| `GET /v1/books/{title}` | Book metadata, schema, alt structs and versions (§6.3.3) |
| `GET /v1/text/{ref}` | Text for a ref or range (§6.3.4) |
| `GET /v1/links/{ref}` | Connections for a ref or range (§6.3.5) |
| `GET /v1/resolve?q=` | Parses any human, Hebrew or URL ref or title: `{ref, he_ref, book, kind}`, or `bad_ref` with suggestions |
| `GET /v1/complete?q=&limit=10` | Title and ref autocomplete (en and he) |
| `GET /v1/search?q=&book=&category=&lang=he&cursor=` | Full-text search (§6.6); `book` and `category` repeat, v2 adds `expand`, `forms`, `drop`, `order` (§6.6a) |
| `GET /v1/calendar?date=YYYY-MM-DD&diaspora=1&custom=ashkenazi` | The day's learning, one item per schedule (§6.7) |
| `GET /v1/library` | The library manifest: `{"format","build_id","dict","books":[{"book","he","file","bytes"}],"links"}` (§7a) |
| `GET /v1/library/{file}` | A library file (book, links file or dictionary), named by its sha256: `immutable`, supports `Range` |
| `GET /healthz`, `GET /metrics` | Ops |

### 6.3 Payloads

#### 6.3.1 Allowed HTML in text
`b, strong, i, em, u, big, small, br, sup, sub, span[class], a[href]` (`a` is rendered as text). Any other tag is a build warning. The client renders unknown tags as their inner text.

**No footnotes** (2026-10-14): the build drops every footnote, its marker (`<sup class="footnote-marker">…</sup>`) and its body (`<i class="footnote">…</i>`, which may hold `<i>` of its own). The library doesn't show them, and their text no longer reaches search. The dump had 402 k footnotes in 186 k segments.
- A body whose closing `</i>` is missing (about 50, mostly notes that end their segment, e.g. Ibn Ezra's English) is dropped to the end of the segment, as the app's parser does. That occasionally drops text that follows the note.
- The dump spells the class many ways: `FOOTNOTE`, `“footnote”`, `""footnote""`, a missing quote (`<i class="footnote>…`), and `endFootnote` for the JPS textual-note markers (`<sup class="endFootnote">-a</sup>`, about 1.9 k). So any `<sup>` or `<i>` whose attributes mention "footnote" (in any case) counts. A plain `<sup>…</sup>` directly before a footnote body is its marker and goes too; other `<sup>` stay. The closing `</sup>` is matched in any case.
- A marker without a closing `</sup>` stays as it is. On the 2025-09-21 dump nothing footnote-like is left after the build.
- The app's parser drops a `<sup>` or `<i>` whose attributes mention "footnote", for texts cached or downloaded before this rule.

#### 6.3.2 `/v1/toc`
```json
{"build_id":"2025-09-21-a1b2c3",
 "tree":[{"kind":"category","en":"Tanakh","he":"תנ״ך","desc":{"en":"…","he":"…"},
          "children":[{"kind":"category","en":"Torah","he":"תורה","children":[
             {"kind":"book","title":"Genesis","he":"בראשית",
              "short":{"en":"Creation, …","he":"בריאת העולם, …"}}]}]}]}
```
A book node has `"dependent":true` when search counts it as a commentary or targum (`search.IsDependent`: a `dependence`, or a category containing "Commentary", "Targum" or " on "); it is omitted otherwise. The app orders downloaded books for offline search by it (texts, then dependent books, each in TOC order). The server adds it when it loads `toc.json`.

#### 6.3.3 `/v1/books/{title}`
```json
{"title":"Genesis","he":"בראשית",
 "alt_titles":{"en":["Bereshit","Gen."],"he":["ספר בראשית"]},
 "categories":["Tanakh","Torah"],
 "desc":{"en":"…","he":"…"}, "authors":[], "comp_date":null,
 "dependence":null, "base_text_titles":[],
 "schema":{"kind":"jagged","address_types":["Perek","Pasuk"],
           "section_names":{"en":["Chapter","Verse"],"he":["פרק","פסוק"]},
           "shape":[31,25,24,26,32,22,24,22,29,32,32,20,18,24,21,16,27,33,38,18,34,24,20,67,34,35,46,22,35,43,54,33,20,31,29,43,36,30,23,23,57,38,34,34,28,34,31,22,33,26]},
 "alt_structs":{"Parasha":[{"en":"Bereshit","he":"בראשית","ref":"Genesis.1.1-6.8"}, …]},
 "versions":[{"id":1,"lang":"he","title":"Miqra according to the Masorah","license":"CC-BY-SA","source":"…","default":true},
             {"id":0,"lang":"en","title":"The Contemporary Torah, JPS 2006","license":"…","default":true}]}
```
Complex books use `{"kind":"complex","children":[{"key":"Introduction","en":"Introduction","he":"הקדמה", ...node}]}`. `shape` is nested for depth greater than 2 (`[[3,4],[5]]`).

#### 6.3.4 `/v1/text/{ref}`
Query: `lang=he,en` (default `he`), `he=<versionId>`, `en=<versionId>` (numeric ids from `/v1/books`, stable within a build; the ETag is the build id so clients never mix builds) (default: the default version for each language).

The response is **always grouped by section**, so the client can derive every segment ref as `section.ref + "." + (first + i)`:
```json
{"ref":"Genesis.1.30-2.2", "he_ref":"בראשית א:ל-ב:ב",
 "versions":{"he":{"id":1,"title":"…"},"en":{"id":0,"title":"…"}},
 "sections":[
   {"ref":"Genesis.1","first":30,"he":["…","…"],"en":["…","…"]},
   {"ref":"Genesis.2","first":1, "he":["…","…"],"en":["…","…"]}],
 "prev":"Genesis.1", "next":"Genesis.3"}
```
- For Talmud, `first` is the segment number. The section ref carries the daf (`Berakhot.2a`).
- `prev` and `next` are the neighbouring **sections**. They cross complex-node boundaries (`Introduction` → `Chapter 1`) and are `null` at the edges of the book.
- A whole book or a large node (more than 2,000 segments) is rejected with `bad_param`, unless `?full=1`. Use packs for whole books.
- Each `he`/`en` array is a single slice of `text.txt` (§4.1), escaped while it's written.

#### 6.3.5 `/v1/links/{ref}`
```json
{"ref":"Genesis.1.1",
 "groups":[{"category":"Commentary","en":"Commentary","he":"מפרשים",
            "books":[{"title":"Rashi on Genesis","he":"רש״י על בראשית","count":3,
                      "links":[{"anchor":"Genesis.1.1","ref":"Rashi_on_Genesis.1.1.1-3","type":"commentary"}]}]}]}
```
Optional `with_text=1&lang=he` inlines the text of each linked ref (capped at 200 links). Groups and their order follow the TOC order of the target book's top category.

**Query algorithm.** `links.bin` is sorted by `(book, slotStart)`. Each book stores `maxSpan`, so a lookup for `[a,b)` binary-searches to `a - maxSpan` and scans to `b`, keeping the intervals that intersect.

**As built (Phase 4).** `links.bin` holds fixed 24-byte records (six LE uint32: `srcStart, srcEnd, dstBook, dstStart, dstEnd, type`), each link stored in both directions, deduplicated. A book's records are `[links_off, links_off+links_n)` in `catalog.json`, with `links_span` as `maxSpan`; `catalog.link_types` names the type ids. Groups: `Commentary` (commentaries whose `base_text_titles` include the queried book), `Targum`, then the target's top category in TOC order, then `Quoting Commentary` (commentaries on other books). `?book=<title>` limits the response to one book, which is how the app fetches texts one book at a time. Each `/v1/text` section also carries `link_counts` (links touching each segment), so the reader needs no extra request (there is no separate counts endpoint). Links whose ref names a book that is in the index but not in the build (no he/en text, dictionaries) are reported as `links_outside_build` and excluded from the resolution target.

### 6.4 Performance budget
| Metric | Target |
|---|---|
| `/v1/text` of one chapter, server time | p50 < 1 ms, p99 < 5 ms (warm) |
| Throughput, one chapter, 4 cores | ≥ 20k req/s |
| RSS excluding page cache | < 200 MB |
| Cold start | < 1 s (mmap + loading the title map) |
| `/v1/search` | p95 < 150 ms |

Benchmarks live in `internal/api/bench_test.go`, and load tests use `oha`/`wrk` against a recorded request mix.

### 6.5 Data updates
KISS: there's no hot reload. Write the new build id to `corpus/CURRENT` and restart the process. Startup is under 1 s and the server is stateless. The ETag changes with the build.

### 6.6 Search
- **Ref jump:** `/v1/resolve` and `/v1/complete`, served from the in-memory title map plus the ref parser. `/v1/complete?q=` returns `{"items":[{kind,ref,title,he,book}]}`: the query as a ref first when it parses as one below the book level, then books whose title (en, he or alternate) starts with the query, then books with a title word starting with it ("Orach" → Shulchan Arukh, Orach Chayim); primary titles rank above alternate ones, then TOC order.
- **Full text, v1 as built (Phase 6):** SQLite FTS5 in `search.sqlite` (read-only, pure-Go driver `modernc.org/sqlite`, so no cgo), written by `sefaria-build`'s index step.
  - One contentless FTS5 table per language (`he`, `en`; `content=''`, `columnsize=0`, `tokenize='unicode61 remove_diacritics 2'`). The text stays in `text.txt`; the index keeps only tokens.
  - **rowid = book position in search order << 24 | slot.** The search order is texts first, then commentaries and targumim (books with a `dependence`, or in a category whose name has "Commentary", "Targum" or " on ", since many modern commentaries have no `dependence`), each in TOC order; the index stores it in a `books(pos, title)` table, and the server refuses an index whose titles aren't in its catalog. FTS5 returns rows in rowid order, so results come in that order with no ranking pass: `תפילין` lists Mishnah, Talmud and halakhah before the Tanakh commentaries. A book is one rowid range, a category is a few (texts, then commentaries), searched in turn; the page cursor is the last rowid (base 36). (Changed from bm25 + TOC boost: ranking every match of a common word can't meet the p95, and a predictable library order suits a reader.)
  - Indexed text is normalised in Go (`search.Normalize`, vectors in `internal/search/testdata/normalize.tsv`, shared with the app): strip tags (inline ones such as `<big>` don't split words) and entities, strip niqqud and cantillation, drop quote marks inside words (רש"י → רשי), turn every other non-letter (maqaf included) into a space, unify final letters, and lowercase Latin.
  - Queries are normalised the same way. v1 supports words (all must match), `"phrases"` and `word*` prefixes (at least 2 letters); a `"` inside a word is gershayim, not a quote.
  - `/v1/search?q=&lang=&book=&category=Tanakh/Torah&cursor=&limit=20` (max 50) returns `{"lang","hits":[{ref,human,he_ref,book,snippet}],"next"}`. `lang` defaults to `he` when the query has Hebrew letters. Snippets are the original text without tags, with matching words in `<b>`, cut to 40 words around the first match.
  - Only default versions are indexed.

### 6.6a Search v2 (built 2026-10-14)
Goals: the server's search is as good as the data allows (Hebrew forms, relevance ranking, any scope), and the phone's offline search gives the same hits for the books it has, within its CPU and memory. Measurements behind the choices below were taken on build 2025-09-21 (250 M Hebrew tokens, 1.28 M distinct normalised Hebrew words).

**One pipeline on both sides.** The server and the app run the same five steps; only step 3 and step 5 differ.
1. Parse and normalise the query (v1 syntax and normaliser, unchanged).
2. Expand each Hebrew word with the **Hebrew forms table** (below), in `search.Expand`. A `word*` takes no forms. In a phrase only the **first word** takes forms: Hebrew prefixes attach to a phrase's first word (ובית המקדש, לבית המקדש). This also keeps a phrase to a few exact alternatives that FTS5 finds fast. (Expanding every word of "שמע ישראל" let through every segment holding any form of both words, and verifying those took over a second.)
3. Find candidates: FTS5 on the server, the book index files on the phone (§7a). On the server each clause is an FTS5 phrase, or an OR of the phrases its forms make, AND across clauses (`search.Expr`).
4. **Verify** every candidate segment with one matcher (Go `search.Match`, ported to Kotlin with shared vectors): all words present, phrases in order and adjacent, each word matched by an allowed form. The matcher reports, per word, which form matched (`exact`, `prefix` or `form`) and where, for ranking, tiers and snippets. Verification makes the candidate step free to over-select: a hash collision or a coarse block only costs time, never a wrong hit.
5. Order: ranked on the server; two tiers on the phone (exact, then expanded), each in search order.

**Hebrew forms table** (`hebrew_forms`), written by a new `lexicon` step of `sefaria-build` from the dump's `word_form` (333 k vocalised forms with headwords in BDB, BDB Aramaic, Jastrow, Klein and Halachic Terminology, most with the refs they occur in) and `lexicon_entry` (108 k entries, with `alt_headwords` and `plural_form`). Only Sefaria's data decides; there are no hand-written word lists.
- A **reading** is (normalised form, normalised headword) with a **weight**: the number of refs of the `word_form` documents that give it (1 when a document has no refs). Vocalised forms that normalise alike add up, which is what separates the readings: מֹשֶׁה has 2,994 refs under משה, מִשֶּׂה almost none under שה.
- **Prefix forms of a word q:** the corpus words f = P + q where P is a legal prefix chain (optional ו, then optional ש, כש, מש or ד, then optional ב, כ, ל or מ, then optional ה), q has at least 2 letters, and the readings of f whose headword is also a headword of q carry at least **50% of f's weight**. Checked on samples: שבת gets בשבת, השבת, לשבת, דשבת (16 forms); שה gets השה, בשה but not משה (0%) or שלשה; הן gets שהן, והן but not כהן (0%); דבר gets הדבר, לדבר but not מדבר (30%: mostly "desert"); אמר gets דאמר, שאמר, לאמר (88%) but not מאמר.
- **All forms of a word q** (opt-in, `forms=all`): the words whose dominant headword (≥ 50% of their weight) is a dominant headword of q, plus their prefix forms; `lexicon_entry`'s `alt_headwords` and `plural_form` add forms to their headword. אמר → אומר, אמרו, ויאמר, …
- Only words that occur in the corpus are listed as forms. A query word that the table doesn't know (18% of Hebrew tokens: abbreviations such as ג"כ, הנ"ל, אע"פ; gematria numbers; names such as הרמב"ם; later rabbinic words such as מבואר, דאמרינן) matches **exactly only**. Coverage by category is 79–88% (Talmud 83%, Halakhah 81%, Tanakh 85%).
- File: `<build>/hebrew_forms.tsv`, plain text and sorted, so `grep` works on it. Each word line is `word<TAB>prefix forms<TAB>dominant headwords`, and each headword line is `=headword<TAB>its words` (multi-word headwords joined by `_`). Fields are space-separated. "All forms" reads a word's headwords, then their lines, so the groups are stored once (writing every word's full list would be tens of millions of entries).
- Served zlib-compressed from `/v1/library` (`<sha256>.sff`, manifest field `forms`). The phone keeps it inflated and reads it by binary search over the file without loading it.
- **As built:** the step takes 45 s and peaks at 1.0 GB. The table has 99,929 words (21,553 with prefix forms) and 35,496 headwords, 4.4 MB (the server holds it in memory: about 21 MB of heap). Coverage of Hebrew tokens is 83.3% (Talmud 84.4%, Halakhah 82.5%, Tanakh 85.6%, Kabbalah 80.4%, Midrash 89.2%).

**Scope.** `book=` and `category=` may each repeat; the scope is the union of every book and category named (`?category=Mishnah&category=Tanakh/Torah&book=Rashi on Genesis`). Repeated parameters, not a comma list, because titles have commas (`Shulchan Arukh, Orach Chayim`). Unknown names fail with `not_found`, naming the first one. On the server a scope is a set of rowid runs, merged and searched in turn; on the phone it's a set of downloaded books.

**Ranking (server only, the default `order=rank`).** `search.Score` gives each verified hit a score.
- **Per clause, BM25-style:** idf × kind weight × saturated term frequency, with the segment's length.
  - Kind weights: exact 1, prefix form 0.85, other form 0.6.
  - idf comes from the index's `df_he`/`df_en` tables (row counts per token, written by the index step). A word's frequency counts its forms too.
  - k1 = 1.2. The length factor b is only 0.3: at 0.75, short commentary quotes and bibliographies beat the long Mishnah they quote.
- **Proximity:** with several clauses, half their idf, divided by 1 + the extra words in the shortest stretch holding all of them.
- **Priors, which multiply the score:** × (1 + 0.3 · ln(1 + the segment's links)), and × 1.5 for a text, not a commentary or targum. Added instead of multiplied, they weighed nothing next to a phrase's idf.
  - The server counts every slot's links once at startup (`[]uint16` per book, about 7 MB). Bucket-level priors lost Genesis 28:17 from בית's top 20.

**Candidates and budget.**
- The FTS5 rowid is `bucket << 40 | position << 24 | slot`. The bucket is a coarse link prior: 0 for 16+ links, 1 for 4–15, 2 for 1–3, 3 for none. FTS5 returns rows bucket by bucket, most-linked first, and in library order within a bucket. A book is up to 4 rowid runs per bucket pass; a category is its runs, in each bucket.
- A ranked search verifies candidates in that order on all cores. It stops at **K = 2,000 matches or 100,000 verified tokens**, whichever comes first, then scores and sorts them (ties in library order).
  - Verifying is most of the cost: about 60 µs a candidate, and the most-linked segments are long, about 340 tokens.
  - The budget depends only on the build and the query, so every page sees the same ranking.
  - Results end at K (`total`); there's no unranked tail.
- The cursor is `r<offset in base 36>`.
- `order=library` merges the four buckets back into place order for its two tiers. Its cursor is the last place, prefixed `2.` in tier 2.
- Tokenizing is the hot path. `Normalize` has fast paths for ASCII and Hebrew letters (2.4× faster, the same output on 770 k sampled segments).

**Index format 2** (`search.IndexFormat`): bucketed rowids, the `df_*` tables, and a `meta` table (format, rows and tokens per language, for the mean length). It's 1.06 GB and takes 12.7 min to build on the USB drive. A server still reads a format-1 index; it ranks it with equal idf and length.

**API changes:**
- `hits[]` gains `match` (`exact`, `prefix` or `form`).
- The response gains `forms: {"<query word>": ["<form>", …]}` (the forms used, so the app can show them as chips) and, for ranked results, `total` (the candidates scored, at most K).
- New parameters: `expand=0` (exact only), `forms=all` (also all forms), and `drop=<form>`, repeatable, to leave out forms the user turned off.
- `order=library` keeps v1's order (tiers in search order, as on the phone). The app uses it to compare against the phone in tests.

**Query test set:** `internal/search/testdata/queries.tsv`.
- One line per query: the query, its parameters (scope and options), refs that must be among the first 20 ranked hits, and refs whose text must not match at all (checked with the matcher).
- `SEFARIA_CORPUS=<corpus root> go test ./internal/api -run TestQueries` runs it on a full build. Lines starting with `!` are known gaps: they run and are reported without failing.
- It's the yardstick for every change to the forms table or the ranking.
- **Status (2026-10-14):** a first draft, written from memory of the sources and still to be checked by hand: 59 lines, 3 of them English. Known gaps: 2 (full against defective spelling: שיעור against the Mishnah's שִׁעוּר).
- **Results:** all 59 pass. Tuning the ranking against it moved the priors from added to multiplied, set b = 0.3, and replaced bucket-level link priors with per-slot counts.

**Latency** (`/v1/search` load test: 40 queries × category filters, 30% second pages, 8 concurrent clients, warm cache, M-series laptop):

| Order | All cores p50 / p95 / p99 | 2 cores (`GOMAXPROCS=2`, like the VPS) p50 / p95 / p99 |
|---|---|---|
| Ranked | 33 / **84** / 116 ms | 87 / **200** / 263 ms |
| Library | 7 / 25 / 64 ms | 7 / 25 / 64 ms |

A single ranked query takes 40–120 ms on 2 cores. The worst case is a phrase made only of very common words (`"אם אין אני לי מי לי"`, about 450 ms). That cost is FTS5's own, and v1 had it too. On a 2-vCPU VPS, 8 concurrent ranked searches exceed the 150 ms p95; options are a bigger VPS, a lower K, or caching ranked candidate lists for page 2 and up (30% of requests in the test).

Heap: 186 MB (catalog 131, forms table 21, slot links 7).

Not yet: abbreviation expansion (ג"כ ↔ גם כן) and the other unknown words, spelling variants (full and defective spelling) from aligned versions, versions other than the defaults, and a context-aware analyser (Dicta's BEREL-seg) for the 18% that `word_form` misses.

### 6.7 Calendar
- `sefaria-build`'s calendar step reads the dump's schedule collections and resolves every ref against the build's catalog into `calendar.json`: per schedule `{id, title{en,he}, kind, entries:[{date, diaspora?, display{en,he}, refs, aliyot?, haftarot?, note?}]}`, each ref as `{ref, human, he_ref, book}` like the rest of the API. The server refuses a `calendar.json` from another build and keeps entries as raw JSON until a day asks for them (about 60,000 entries, 18 MB, 20 MB of heap).
- Schedules, in response order: `parashat_hashavua` (`parshiot`; one entry per Shabbat or holiday reading for Israel and one for the diaspora), `daf_yomi`, `mishnah_yomit`, `rambam_1`, `rambam_3`, `halakhah_yomit`, `arukh_hashulchan`, `tanakh_yomi`, `yerushalmi_yomi`, `tanya_yomi`, `tikkunei_zohar` and `daf_a_week`. Coverage ends where Sefaria's data does (Daf Yomi in June 2027, Tikkunei Zohar in 2024); a schedule with no entry for the day is left out.
- Kinds: `daily` (the entry dated that day), `week_ahead` (the parasha: the first reading on or after the day, within 6 days, matching `diaspora`) and `week_behind` (Daf a Week: the week that began on the last Sunday).
- Ref fixes, since the schedules were written against other editions: a Daf Yomi entry ("Berakhot 2") is the whole daf, `2a-2b`, or only the amud that exists on a tractate's first or last daf (Tamid 25b, Berakhot 64a); Shekalim maps through the Jerusalem Talmud's "Daf Yomi" alt structure; a range that runs past the text is cut back to the sections that exist. Placeholders in the dump (`Numbers 29:x`) are dropped. Display names: the dump's `displayValue` where it has one, the parasha's term in Hebrew (joined parshiot half by half), the daf as "Bekhorot 24" / "בכורות כד" in the library's spelling, else the human ref.
- `GET /v1/calendar?date=YYYY-MM-DD&diaspora=1&custom=ashkenazi` returns `{date, diaspora, custom, items:[{id, title, display, date?, note?, ref, human, he_ref, book, refs?, aliyot?}]}`. The date is required, because "today" depends on the reader's time zone and the response must stay a function of the URL. `diaspora=0` is Israel. `custom` (`ashkenazi` or `sephardi`) picks the haftarah, which comes as its own item (`haftarah`) after the parasha. `date` on an item is the entry's own date when it isn't the day asked (the coming Shabbat); `ref` is the first of `refs`. Errors: 400 `bad_param`, 503 `calendar_unavailable`.

## 7. Offline packs (removed)
Phase 5 shipped one SQLite file per book holding the API's own responses (zlib per row) plus the book's FTS tables: 5.1 GB for the library. The library files (§7a) replaced them on 2026-10-13 at a seventh of the size, and `sefaria-pack`, `/v1/packs` and `/v1/b/{build}/packs/{file}` were removed. The app deletes old packs on first launch.

## 7a. Library files
**As built (2026-10-13):** `sefaria-build`'s library step writes `<build>/library/`. The server stores data uncompressed and response-ready; the phone keeps this compressed copy and inflates only what it reads.

- **One file per book** (`<sha256>.sfb`): `"SFB1"`, the header length (uint32 LE), a JSON header, then zlib blocks. The header gives the book's titles, the dictionary it needs, the metadata block (the `/v1/books` response) and, per default version, the blocks: `[first slot, offset, length]`. A block inflates to whole lines, one per slot, about 64 KB of text (a longer segment gets a block of its own).
- **One preset dictionary** (32 KB, deflate's window), trained once with `klauspost/compress/dict` and kept in the corpus root (`library.dict`). Every book file depends on it, so retraining it turns an update into a full download. On 64 KB blocks it gains little (27.1% → 26.2% of raw); it matters for small books, half of which are under one block.
- **Nothing build-specific in a book file**, so an unchanged book keeps its bytes and its name across builds, and an update downloads only the books whose name changed. (`/v1/books` no longer returns `links_off/n/span` for this reason.)
- **One links file** (`<sha256>.sfl`) for the whole library, because a link joins two books: kept inside book files, a new commentary would change the book it comments on. `"SFL1"`, header length, JSON header (link types, top TOC categories, and per book its title, the book file the records belong to, and two spans), then per book: a zlib entry (titles, categories, dependence, collective title, schema: enough to group links and format refs into books that aren't downloaded) and its `links.bin` records as zlib-compressed uvarint columns (source start as a delta, source length, target book, target start, target length, type with the coarse flags).
- **The app answers like the server** from these files: section text with link counts (`/v1/text`), grouped connections with or without text (`/v1/links`), and full-text search by scanning the downloaded text with the shared normaliser (`/v1/search`). The Go test `TestLibrary` writes the app's fixture (the library of the test corpus plus that server's responses) and the app's `LibraryTest` checks it reproduces them exactly.
- **Sizes** (build 2025-09-21): 6,504 books, 752.9 MB (26.3% of 2,862 MB of default text), plus the links file (19.8 MB, 6.63 M records) and the 32 KB dictionary. The packs were 5.1 GB. The library step takes 3.5 min with a new dictionary, 1.5 min after. The check step reads every file back and compares each line and record with the corpus.
- **Book index files** (Search v2, §6.6a; built 2026-10-14): `<sha256>.sfi` next to each book file, written with it by the library step and downloaded with it.
  - Layout: `"SFI1"`, header length, JSON header (book, the `.sfb` whose blocks it lists, normaliser version `search.NormalizeVersion`, and per text its words, hash bits, blocks and three spans), then per default version three parts, **uncompressed** so a lookup reads only what it needs:
    - **Skip table:** every 256 words, the group's first hash, then bit offsets into the hashes and the postings.
    - **Hashes:** the book's distinct words as hashes, sorted. The hash is FNV-1a 64 of the token, then murmur3's 64-bit finaliser; FNV alone left the top bits nearly equal for short words. Only the top ⌈log₂ words⌉ + 8 bits are kept, and stored as Golomb–Rice gaps (k = 8).
    - **Postings:** per word, its block count in Elias gamma, its first block in ⌈log₂ blocks⌉ bits (none for a one-block book), then gaps in gamma.
  - A lookup binary-searches the skip table and decodes at most 256 hashes and postings (`bookfile.Index.Blocks`, `IndexFile.blocks` in the app). A false hash match (about 1 in 256 lookups of an absent word) costs one extra block to read, never a wrong hit, since every candidate is verified.
  - Block granularity, because segment postings measured 2.5 times the size for little gain: verifying a 64 KB block takes about 1 ms.
  - Hashes instead of ids into a shared word list, so an index depends only on its book's text and the normaliser: it changes with its book and keeps its name across builds. Changing the normaliser changes every index file, not the books.
  - **Sizes:** 109.6 MB for 6,504 books, 14.6% of the book files. Byte-sized uvarint postings had made it 200 MB (26.6%); bit-coding them halved it.
  - The library step now takes 2.8 min. The check step looks up every word of every block in its index.
  - Manifest entries gain `index` and `index_bytes`.
- **The Hebrew forms table** (§6.6a) is zlib-compressed into `<sha256>.sff` and listed in the manifest as `forms` (0.96 MB). It changes independently of books and indexes. The check step inflates it and compares it with `hebrew_forms.tsv`.
- `GET /v1/library` serves `manifest.json`; `GET /v1/library/{file}` serves `.sfb`, `.sfi`, `.sfl`, `.dict` and the forms table with `Cache-Control: immutable` and `Range`, so a CDN can serve them unchanged. A file's name is its checksum.
- **Codec decision (2026-10-13): zlib.** Android inflates it with no extra library. zstd with a trained dictionary would be 660 MB instead of 753 MB at the same decode speed, but needs a library on every platform (zstd-jni, libzstd on iOS); zlib's preset dictionary isn't in Apple's Compression framework, .NET's `ZLibStream` or browsers either, so an iOS or desktop port would link libz or drop the dictionary (about 776 MB). Revisit before such a port, and preferably before release: a new codec changes every file name, so every user downloads their library again.
- Not yet: a signed manifest, sharing books between phones, versions other than the defaults.

## 8. Operations
- **Deploy:** one VPS (2 vCPU / 4 GB / 40 GB SSD) running systemd + Caddy (TLS, HTTP/3). An optional Cloudflare layer in front can cache everything, because all endpoints are cacheable.
- **Config** through flags and environment: `-data`, `-addr`, `-log-level`. There are no hardcoded paths.
- **Observability:** structured access logs (slog), Prometheus `/metrics` (latency histograms per route, cache hits, build id), and `/healthz`.
- **Abuse protection:** a per-IP token bucket (5 requests/s, burst 30) on `/search` and `/links?with_text=1`; behind a loopback proxy the client is the last `X-Forwarded-For` address. Over the limit: 429 `rate_limited` with `Retry-After`.
- **Data refresh:** download a new Sefaria dump and run `sefaria-build`: it writes a new build, runs every step and, if the check passes, points `corpus/CURRENT` at it; then restart the server. Library files of unchanged books keep their names, so apps download only what changed.

## 9. Testing
- `internal/ref`: test vectors (§3.3) with round-trips (canonical ↔ human ↔ Hebrew), plus fuzzing (`go test -fuzz`).
- **Golden refs:** a fixed list (`Genesis.1`, `Genesis.1.30-2.2`, `Berakhot.2a`, `Shulchan_Arukh,_Orach_Chayim.1.1`, a commentary with a default node, a complex book with an introduction, a Talmud range across dafim, and so on). Each has expected segment counts and hashes of the first and last segments.
- **Build invariants:** every book has at least one version; slot counts are consistent; no `.default.` appears in any ref; and the fraction of resolved links is above a threshold.
- API contract tests: JSON schema snapshots per endpoint.

## 10. Licensing and attribution
Each version carries `license` and `source`, and the app shows them in the reader's version info. The builder can exclude versions by license (`-exclude-license CC-BY-NC`) in case the distribution model requires it. Sefaria is a trademark, so pick a distinct app name before publishing.
