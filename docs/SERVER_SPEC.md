# Server Specification

_Describes the server as built (build `2025-09-21-20261013T2345`). Companion docs: [APP_SPEC.md](APP_SPEC.md), [ROADMAP.md](ROADMAP.md)._

## 1. Goals

- Serve Sefaria's library (structure, Hebrew and English texts, links, search, calendars) to a native Android app, and give the app files it can read offline.
- **Fast:** a chapter or daf in under 5 ms at p99 on a warm page cache.
- **Lean:** one static Go binary over read-only, memory-mapped files. Cold start under 1 s. A 2 vCPU / 4 GB VPS is enough.
- **Stateless and cacheable:** every response is a function of `(build_id, request)`, so any CDN can cache it.
- **Reproducible data:** one command turns a Sefaria Mongo dump into a validated build.

**Not goals:** user accounts, sync, source sheets or writes of any kind (user data stays on the phone); full parity with sefaria.org (topics, manuscripts, sheets).

**KISS.** Choose the simplest design that meets the targets, and add complexity only when a measurement asks for it. Data is in plain files where possible (`text.txt` and `hebrew_forms.tsv` work with `grep`); the server is one process with no hot reload, no background jobs and one cache of its own (the last search rankings, §6.6.3; for the rest the OS page cache is enough). Dependencies: the Mongo driver's BSON reader (builder), `modernc.org/sqlite` (pure Go, no cgo) and `klauspost/compress` (to train the library dictionary).

## 2. Overview

```
 Mongo dump (bson) ─► sefaria-build ─► corpus/<build_id>/ ─► sefaria-server ─► JSON over HTTP/2 ─► app
                       (steps, ~25 min)    (immutable)          (mmap, stateless)
                                          library/*.sfb … ─────────────────────► app (offline files)
```

Go module `sefaria` in `server/`:

| Path | Role |
|---|---|
| `cmd/sefaria-build` | Dump → build, in steps: corpus, calendar, lexicon, index, library, check (§5) |
| `cmd/sefaria-server` | The HTTP server (§6) |
| `internal/ref` | **The** ref parser and formatter (§3), used by the builder, the server and the tests |
| `internal/catalog` | Books, schema nodes, shapes, versions (`catalog.json`) |
| `internal/corpus` | Read-only access to a build: catalog plus memory-mapped text and offsets; also its writer |
| `internal/hebrew` | Gematria, title normalisation, niqqud stripping |
| `internal/links` | Link records (`links.bin`) |
| `internal/search` | Normaliser, forms table, matcher, ranking, FTS5 index (§6.6) |
| `internal/calendar` | Learning schedules (§6.7) |
| `internal/bookfile` | Library files: book, index, links, forms and word filter files (§7) |
| `internal/fuse` | Binary fuse filters, for the word filter file (§7.3) |
| `internal/api` | Handlers, JSON writing, errors, rate limit |
| `internal/assert` | Debug assertions (§9) |

## 3. Refs

Every component speaks refs, so this is the most important part of the spec.

### 3.1 Concepts
- **Book (index):** a work, named by its primary English title (`Genesis`, `Shulchan Arukh, Orach Chayim`, `Rashi on Genesis`).
- **Schema node:** a **complex node** (named children, such as `Introduction`) or a **jagged-array node** (numbered levels with address types and section names, such as `["Perek","Pasuk"]`). A node with `default: true` has no name in refs.
- **Segment:** a leaf string, the smallest addressable unit (a verse, a line of Talmud, a se'if).
- **Section:** the level just above segments (a chapter, an amud). It's the unit of paging.
- **Slot:** every segment position of a book has a dense index `0..N-1` in canonical order (§4.2). **Every range is resolved in slot space.**

### 3.2 Address types
| Address type | URL form | Hebrew form | Index → label |
|---|---|---|---|
| `Integer`, `Perek`, `Pasuk`, `Mishnah`, `Halakhah`, `Siman`, `Seif`, `SeifKatan`, `Volume`, `Section` | `1`, `2`, … | gematria `א`, `ב`, … `טו`, `טז` | `i+1` |
| `Talmud` | `2a`, `2b` | `ב.` / `ב:` (display `ב ע״א`) | `i/2+1` and `a`/`b` (index 2 → `2a`) |

The builder fails on an address type that isn't in this table; a new type comes with tests.

**Numbering offsets.** A few books (Zohar, Sulam on Zohar, Talmud Eser HaSefirot) number paragraphs across chapters (the dump's `index_offsets_by_depth`). A jagged node can carry `offsets: {top, sub}`: index `i` at level 0 is labelled `i+1+top`, and index `i` at level 1 inside top-level section `t` is labelled `i+1+sub[t]`. Parsing subtracts the offset and formatting adds it. Deeper levels don't occur.

### 3.3 Grammar

**URL (canonical) form**, used in API paths, cache keys and storage:
```
ref      := book ( ",_" node )* ( "." section )* ( "-" end )?
book     := title with spaces as "_"              Shulchan_Arukh,_Orach_Chayim
node     := complex-node title, "_" for spaces    (left out for default nodes)
section  := integer | daf                         1, 31, 2a
end      := section ( "." section )*              right-aligned:
            Genesis.1.1-5      = Genesis.1.1 .. Genesis.1.5
            Genesis.1.30-2.3   = Genesis.1.30 .. Genesis.2.3
```

**Human form** (Sefaria's, also used in the dump's links): `Genesis 1:1-5`, `Berakhot 2a:3`, `Shulchan Arukh, Orach Chayim 75:2`, `Pesach Haggadah, Kadesh 2`.

**Hebrew form:** `בראשית א:א`, `ברכות ב.`, `ברכות ב ע״א ג`, `שולחן ערוך, אורח חיים עה:ב`.

**Parsing:**
1. Match the longest known title prefix (English or Hebrew, primary or alternate, and `term` titles), ignoring case and whitespace, with `_` as a space.
2. Descend complex nodes by title; skip default nodes.
3. Parse the sections by the node's address types (`:`, `.` and spaces all separate). A daf without an amud (`Nedarim 37`, `נדרים לז`) is both amudim, or the one the text has: a tractate's last daf often ends on amud a (`Berakhot 64` is `Berakhot.64a`) and some start on amud b. A trailing dash (`Genesis 1-`) is no range.
4. Check against the book's shape: a well-formed ref out of range is `ref_out_of_range`.
5. The result is `Ref{book, node, sections, toSections}`, which resolves to slots `[start, end)`.

An input over 512 bytes is refused (`bad_ref`): the longest real ref is under half of that, and finding where a title ends tries every separator.

`internal/ref/testdata/vectors.tsv` holds the test vectors (input → canonical → human → Hebrew → slot range) on a fixture catalog. The app's Kotlin parser runs the same file (APP_SPEC §8).

## 4. Build format (on disk)

```
corpus/
  CURRENT -> <build_id>      symlink to the build the server serves
  library.dict               the library's preset dictionary (§7), shared by every build
  <build_id>/                <dump date>-<build time UTC>, e.g. 2025-09-21-20261013T2345
    manifest.json            build id, dump date, counts, default-version policy
    catalog.json             every book: titles, categories, schema with shapes and slot ranges,
                             alt structs, versions and where their text is
    toc.json                 ordered category tree
    text.txt                 every segment of every version, one per line
    offsets.bin              per version, slots+1 uint32 LE line offsets from the version's base
    links.bin                link records, both directions (§6.5)
    calendar.json            learning schedules (§6.7)
    hebrew_forms.tsv         Hebrew forms table (§6.6.2)
    search.sqlite            full-text index (§6.6)
    library/                 the app's offline files and their manifest.json (§7)
    report.md, report.json   validation report
```

### 4.1 Text
Each segment is one line of `text.txt`; an empty slot is an empty line. A version's slots are contiguous, so any slot range `[a,b)` of version `v` is one slice, `text.txt[base(v)+off(v,a) : base(v)+off(v,b)]`, and splitting it on `\n` gives the segments. The server JSON-escapes the slice while writing the response. Ranges live in slot space, so a range can't cross books or versions.

At build time: `\r` is stripped, `\n` becomes `<br>`, segments are trimmed, footnotes are removed (§6.3.1), other HTML is kept and counted in the report.

### 4.2 Slot layout
- Slot order is a depth-first walk of the schema: complex children in schema order, jagged arrays in index order.
- A jagged array's shape is the **union across the book's versions** (at each level, the longest). So **slot `i` is the same ref in Hebrew and English**, and bilingual alignment is free.
- Gaps (empty strings or nulls in the dump) stay as empty slots, so numbering stays right.

### 4.3 Sizes (build 2025-09-21)
6,504 books, 10,636 Hebrew and English versions, 3.49 M slots. `text.txt` 3.2 GB, `offsets.bin` 38 MB, `links.bin` 159 MB, `catalog.json` 24 MB, `search.sqlite` 1.0 GB, `library/` 0.9 GB.

## 5. Builder (`sefaria-build`)

One command runs every step on a new build directory and moves `CURRENT` to it only when every step, the check included, has passed. `-steps a,b` re-runs some steps on an existing build (`-build`, default `CURRENT`).

| Step | Writes | Notes |
|---|---|---|
| `corpus` | `catalog.json`, `toc.json`, `text.txt`, `offsets.bin`, `links.bin`, `manifest.json`, report | §5.1 |
| `calendar` | `calendar.json` | Seconds (§6.7) |
| `lexicon` | `hebrew_forms.tsv` | 45 s, 1.0 GB peak (§6.6.2) |
| `index` | `search.sqlite` | 12.7 min on the USB drive (§6.6) |
| `library` | `library/` | 2.8 min (§7) |
| `check` | — | Invariants, golden refs, every library file read back (§9) |

Flags: `-dump` (default the KINGSTON drive's dump), `-out` (default `../corpus`), `-langs he,en`, `-books 'A|B'` (a subset, for a dev build), `-exclude-license CC-BY-NC,Copyright`, `-dict`.

### 5.1 The corpus step
1. **Index and terms.** Read `index.bson`, `category.bson` and `term.bson`; skip `_unlisted`. Build node trees, title tables (en and he, primary and alternate), `dependence`, `base_text_titles`, `collective_title`, `alt_structs`, descriptions, and Hebrew category and author names (from `topics.bson`).
2. **Shapes** (first pass over `texts.bson`). For each `(book, lang, version)`, walk the text **together with the schema**; record shapes and segment counts; compute union shapes and slot layouts.
3. **Default version** per `(book, lang)`: among versions with at least 50% of the best coverage, the highest `priority`, then `isPrimary`, then the most filled segments, then the title. Every version is kept and served; the manifest records the policy.
4. **Text** (second pass): normalised segments into `text.txt` and `offsets.bin`.
5. **TOC:** the ordered tree from `category.bson` and each book's `order` (commentaries follow their base text), with en/he names and descriptions.
6. **Links:** stream `links.bson`, parse both refs into slot intervals, store each link in both directions with its type. Unresolved refs go to the report, never silently into the data.
7. **Report:** counts per stage, unresolved link refs by reason, empty books and versions, unsupported books (dictionaries), and the HTML tag census.

The full corpus step takes about 5 min and stays within bounded memory (it streams).

## 6. HTTP API

### 6.1 Conventions
- Read-only `GET` under `/v1`; JSON is `application/json; charset=utf-8`. Every response has `X-Build-Id`.
- Go `net/http`. Over TLS (`-tls-cert`, `-tls-key`): HTTP/2 by ALPN and HTTP/1.1. Plain HTTP: HTTP/1.1 and HTTP/2 with prior knowledge (h2c), which the app's debug builds use. In production Caddy terminates TLS (HTTP/2 and HTTP/3 to the app) and speaks HTTP/1.1 to the server.
- **Caching:** `ETag: "<build_id>"` and `Cache-Control: public, max-age=86400, stale-while-revalidate=604800`; `If-None-Match` gives `304`, also when it lists several ETags or a cache in between made ours weak (`W/"…"`). Two responses differ: `/v1/manifest` is `no-cache` (it is how a client learns that the build changed, so it is asked for every time; an unchanged one is a `304`), and `/v1/library` has its own checksum as its ETag (§7.1). Library files are named by their sha256 and served `immutable` (§7).
- **Compression:** gzip at the fast level for JSON over 1 KB. The responses that are the same for every request (`/v1/manifest`, `/v1/toc`, `/v1/toc.sqlite`, `/v1/library`) are gzipped once at load at the best level: `/v1/library` went from 17 ms and 658 KB a request to 4 ms and 632 KB, `/v1/toc` from 7 ms and 248 KB to 1 ms and 209 KB.
- **Errors:** a status and `{"error":{"code":"…","message":"…"}}`, with `Cache-Control: no-store`.

| Code | Status | When |
|---|---|---|
| `bad_ref`, `bad_param` | 400 | Unparseable ref; bad parameter |
| `too_large` | 400 | A text over 2,000 segments without `full=1` |
| `ref_not_found`, `ref_out_of_range`, `book_not_found`, `version_not_found`, `not_found` | 404 | |
| `rate_limited` | 429 | With `Retry-After` (§8) |
| `search_failed`, `search_unavailable`, `calendar_unavailable` | 503 | Search timed out (2 s) or the build has no index or calendar |
| `search_busy` | 503 | With `Retry-After`: every search slot was taken for a second (§6.6.3) |
| `internal` | 500 | A bug: the handler panicked (logged with its stack) |

A query over 32 words or 300 letters, and a ref over 512 bytes, are `bad_param` / `bad_ref`.

### 6.2 Endpoints

| Path | Returns |
|---|---|
| `/v1/manifest` | The build's `manifest.json`, plus `library`: the checksum of the build's library listing (the ETag of `/v1/library`; `""` without library files) |
| `/v1/toc` | Ordered category tree (§6.3.2) |
| `/v1/toc.sqlite` | The same tree as a SQLite file for the app's database (§6.3.3) |
| `/v1/books/{title}` | Book metadata, schema, alt structs and versions (§6.3.4) |
| `/v1/text/{ref}` | Text of a ref or range, grouped by section (§6.3.5) |
| `/v1/links/{ref}` | Connections of a ref or range (§6.5) |
| `/v1/resolve?q=` | Any human, Hebrew or URL ref or title: `{ref, human, he_ref, book, kind}` (kind: `book`, `node`, `section`, `segment`, `range`) |
| `/v1/complete?q=&limit=` | Ref and title completion (§6.6.4) |
| `/v1/search?q=…` | Full-text search (§6.6) |
| `/v1/calendar?date=&diaspora=&custom=` | The day's learning (§6.7) |
| `/v1/library` | The library manifest (§7) |
| `/v1/library/{file}` | A library file |
| `/healthz` | `ok` |

### 6.3 Payloads

#### 6.3.1 HTML in text
Allowed: `b, strong, i, em, u, big, small, br, sup, sub, span[class], a[href]` (`a` shows as text). Other tags are counted in the report; the app shows their inner text.

**No footnotes.** The build drops every footnote marker (`<sup class="footnote-marker">…</sup>`) and body (`<i class="footnote">…</i>`, which may contain `<i>` of its own): the library doesn't show them and search shouldn't find their text. The dump spells the class many ways (`FOOTNOTE`, `“footnote”`, a missing quote, `endFootnote` for JPS textual notes), so any `<sup>` or `<i>` whose attributes mention "footnote", in any case, counts. A plain `<sup>` right before a footnote body is its marker and goes too. A body with no closing `</i>` is dropped to the end of the segment, as the app's parser does. The 2025-09-21 dump had 402 k footnotes in 186 k segments; none are left after the build.

#### 6.3.2 `/v1/toc`
```json
{"build_id":"2025-09-21-20261013T2345",
 "tree":[{"kind":"category","en":"Tanakh","he":"תנ״ך","desc":{"en":"…","he":"…"},"short":{"en":"…","he":"…"},
          "children":[{"kind":"category","en":"Torah","he":"תורה","children":[
             {"kind":"book","title":"Genesis","he":"בראשית","short":{"en":"Creation, …","he":"בריאת העולם, …"}}]}]}]}
```
Categories come before books at each level. A book has `"dependent":true` when search counts it as a commentary or targum (`search.IsDependent`: a `dependence`, or a category containing "Commentary", "Targum" or " on "). The server adds the flag when it loads `toc.json`, so older builds get it too. 7,752 nodes, 1.3 MB.

#### 6.3.3 `/v1/toc.sqlite`
The tree of `/v1/toc` as a SQLite file (`application/vnd.sqlite3`), built when the server loads the build. The schema is `internal/api/testdata/toc_schema.sql`, `PRAGMA user_version = 1`:
- `meta(key, value)` with `build_id`;
- `toc_node(id, parent, kind, en, he, title, desc_en, desc_he, short_en, short_he, dependent)`, the nodes in pre-order: `id` is the position, `parent` is NULL at the top, missing text is `''`.

The app attaches the file and copies `toc_node` into its Room table of the same name (APP_SPEC §6.3), so the two must keep the same columns; the app's `TocRepositoryTest` checks them against the schema file. A change of columns is a new `user_version`.

Size: 1.2 MB, 287 KB gzipped (`/v1/toc` is 248 KB gzipped at the fast level). Why SQLite for the tree: the app copies it with one `INSERT … SELECT` (about 5 ms) instead of decoding JSON and inserting 7,752 rows. It isn't worth it for the other files: measured as SQLite, the forms table, calendar and library manifest are 40–160% bigger to download, and the app reads the forms table straight from the file anyway.

#### 6.3.4 `/v1/books/{title}`
The book's catalog entry: `title`, `he`, `alt_titles`, `categories`, `he_categories`, `order`, `dependence`, `base_text_titles`, `collective_title`, `authors`, `author_names`, `desc`, `short_desc`, `schema`, `alt_structs`, `slots`, `versions`.
- A schema node has `key`, `en`, `he`, `alt_titles`, `default`, and either `children` (complex) or `address_types`, `section_names`, `shape`, `offsets` (jagged), plus its slot range `slot_start`, `slot_end`. `shape` is nested for depth over 2 (`[[3,4],[5]]`).
- `alt_structs` maps a name (`Parasha`) to nodes `{en, he, ref, refs, children}`.
- A version is `{id, lang, title, license, source, priority, default, filled}`. Ids are stable within a build only, so clients never mix builds (the ETag is the build id).

The library's book files carry this same response (§7).

#### 6.3.5 `/v1/text/{ref}`
Query: `lang=he,en` (default `he`), `he=<id>`, `en=<id>` (default: each language's default version), `full=1`.

The response is grouped by section, so every segment ref is `section.ref + "." + (first + i)`:
```json
{"ref":"Genesis.1.30-2.2", "he_ref":"בראשית א:ל-ב:ב", "book":"Genesis",
 "versions":{"he":{"id":1,"title":"…"},"en":{"id":0,"title":"…"}},
 "sections":[
   {"ref":"Genesis.1","he_ref":"בראשית א","first":30,"he":["…","…"],"en":["…","…"],"link_counts":[3,5]},
   {"ref":"Genesis.2","he_ref":"בראשית ב","first":1,"he":["…","…"],"en":["…","…"],"link_counts":[9,4]}],
 "prev":"Genesis.1", "next":"Genesis.3"}
```
- For Talmud the section ref carries the amud (`Berakhot.2a`) and `first` is the line.
- `prev` and `next` are the neighbouring sections; they cross complex-node boundaries and are `null` at the ends of the book.
- `link_counts`: links touching each segment (§6.5), so the reader needs no other request.
- More than 2,000 segments (a whole book, a large node) is `too_large` unless `full=1`.

### 6.4 Performance (measured)
| Metric | Target | Measured (M-series laptop) |
|---|---|---|
| `/v1/text`, one chapter | p99 < 5 ms | 92–105 k req/s plain, 38 k gzipped, p99 ≤ 2 ms |
| Memory | < 200 MB RSS without page cache | Heap 186 MB (catalog 131, forms table 21, slot links 7) |
| Cold start | < 1 s | 1.0 s: the parts of a build load side by side (1.5 s one after another) |
| `/v1/search` | p95 < 150 ms | 84 ms on all cores, **200 ms on 2 cores** (§6.6.5) |

### 6.5 Links
```json
{"ref":"Genesis.1.1",
 "groups":[{"category":"Commentary","en":"Commentary","he":"מפרשים","count":45,
            "books":[{"title":"Rashi on Genesis","he":"רש״י על בראשית","collective":"Rashi","count":3,
                      "links":[{"anchor":"Genesis.1.1","ref":"Rashi_on_Genesis.1.1.1-3","type":"commentary"}]}]}]}
```
- **Storage:** `links.bin` holds 24-byte records (six uint32 LE: `srcStart, srcEnd, dstBook, dstStart, dstEnd, type`), each link in both directions, deduplicated, sorted by `(book, srcStart)`. A book's records are `links_off..+links_n` in the catalog; `links_span` is its longest source span, so a lookup of `[a,b)` binary-searches to `a - span` and scans to `b`.
- **Groups:** `Commentary` (commentaries whose `base_text_titles` include the queried book), `Targum`, then the target's top category in TOC order, then `Quoting Commentary` (commentaries on other books). `collective` is the commentator's collective title, so the app can pin "Rashi" across books.
- **Query:** `with_text=1&lang=he,en` adds each link's text (up to 200 links, rate-limited); `book=<title>` keeps one book's links, which is how the app fetches texts one book at a time.
- Links anchored to a whole section (`Berakhot 2a`) show on the section, not on each segment, and aren't counted per segment.
- **Build 2025-09-21:** 3.78 M links, 6.63 M records. 99.1% of links between books in the build resolve; 544 k refs point at books left out on purpose (dictionaries, German-only commentaries, counted as outside the build); 27.8 k are out of range in the dump's own data (`Genesis 48:26`); 406 are malformed; 13 name unknown titles. Genesis 1:1 (1,376 links) answers in 6 ms.
- Against sefaria.org on 20 refs: Genesis 1:1 shows Rashi 3, Onkelos 1, Ramban 6, as on the site; 69% of books appear on both sides and 81% of those have the same count. The rest is mostly newer data on the live site.

### 6.6 Search

Search runs the same pipeline on the server and the phone; only finding candidates and ordering differ:
1. Parse and normalise the query.
2. Expand each Hebrew word with its forms (`search.Expand`).
3. Find candidates: FTS5 on the server, book index files on the phone (§7.2).
4. **Verify** each candidate segment with one matcher (`search.Match`, ported to Kotlin with shared vectors): every word present, phrases in order and adjacent, each word matched by an allowed form. It reports each word's match kind (`exact`, `prefix`, `form`) and position. Since every hit is verified, the candidate step may over-select: a hash collision or a coarse block costs time, never a wrong hit.
5. Order: ranked on the server; on the phone, two tiers (exact, then forms), each in library order.

#### 6.6.1 Normalising and query syntax
`search.Normalize` (vectors in `internal/search/testdata/normalize.tsv`, shared with the app) strips tags (inline tags such as `<big>` don't split words) and entities, strips niqqud and cantillation, drops quote marks inside words (רש"י → רשי), turns every other non-letter (maqaf included) into a space, unifies final letters, lowercases Latin and folds Latin diacritics. Queries are normalised the same way.

Syntax: words (all must match), `"phrases"`, and `word*` prefixes (at least 3 letters, a shorter one matches exactly: before its first row the index merges the lists of every word with the prefix, 0.4 s for `שב*` against 35 ms for `שבת*`; no forms; online only in the app, since the phone's indexes hold whole-word hashes). A query has at most 32 words and 300 letters. A `"` inside a word is gershayim, not a quote. Only default versions are indexed.

#### 6.6.2 Hebrew forms table
Written by the `lexicon` step from the dump's `word_form` (333 k vocalised forms with headwords from BDB, BDB Aramaic, Jastrow, Klein and Halachic Terminology, most with the refs they occur in) and `lexicon_entry` (108 k entries, with `alt_headwords` and `plural_form`). Only Sefaria's data decides; there are no hand-written word lists.
- A **reading** is (normalised form, normalised headword) with a **weight**: the refs of the `word_form` documents that give it (1 for a document with none). Vocalised forms that normalise alike add up; that's what separates readings: מֹשֶׁה has 2,994 refs under משה, מִשֶּׂה almost none under שה.
- **Prefix forms of q:** corpus words f = P + q, where P is a legal prefix chain (optional ו, then optional ש, כש, מש or ד, then optional ב, כ, ל or מ, then optional ה), q has at least 2 letters, and readings of f whose headword is a headword of q carry at least **50% of f's weight**. So שבת gets בשבת, השבת, לשבת; שה gets השה but not משה (0%); הן gets שהן but not כהן; דבר gets הדבר but not מדבר (30%, mostly "desert").
- **All forms of q** (opt-in): words whose dominant headword (≥ 50% of their weight) is a dominant headword of q, plus their prefix forms; `alt_headwords` and `plural_form` add forms. אמר → אומר, אמרו, ויאמר, …
- In a phrase only the **first word** takes forms (prefixes attach to a phrase's first word), which also keeps a phrase to a few exact alternatives that FTS5 finds fast.
- A word the table doesn't know (17% of Hebrew tokens: abbreviations, gematria, names, later rabbinic words) matches **exactly only**.
- File: `hebrew_forms.tsv`, sorted text. A word line is `word<TAB>prefix forms<TAB>dominant headwords`; a headword line is `=headword<TAB>its words` (multi-word headwords joined by `_`); fields are space-separated. 99,929 words (21,553 with prefix forms) and 35,496 headwords, 4.4 MB. Coverage of Hebrew tokens: 83.3% (Talmud 84.4%, Halakhah 82.5%, Tanakh 85.6%, Kabbalah 80.4%, Midrash 89.2%). The phone gets it as a library file (§7).

#### 6.6.3 Index and ranking (server)
- `search.sqlite`: one contentless FTS5 table per language (`he`, `en`; `content=''`, `columnsize=0`, `tokenize='unicode61 remove_diacritics 2'`) over normalised text; the text itself stays in `text.txt`. Format 2 adds `df_he`/`df_en` (rows per token, for idf), a `books(pos, title)` table, and `meta` (format, rows and tokens per language). 3.22 M Hebrew and 0.67 M English rows, 1.06 GB. The server refuses an index whose titles aren't in its catalog.
- **Library order** puts texts first, then commentaries and targumim (`IsDependent`), each in TOC order.
- **rowid** = `bucket << 40 | position in library order << 24 | slot`. The bucket is a coarse link prior: 0 for 16+ links, 1 for 4–15, 2 for 1–3, 3 for none. FTS5 returns rows in rowid order, so candidates come most-linked first, in library order within a bucket. A book is up to 4 rowid runs; a scope is a merged set of runs.
- A ranked search verifies candidates on all cores and stops at **2,000 matches or 100,000 verified tokens** (verifying is most of the cost: about 60 µs a candidate). The budget depends only on the build and the query, so every page sees the same ranking; results end there (`total`). A third limit is time: after 1.5 s it ranks what it has.
- **One cursor a search**, not a query per batch of candidates: the index's cost before its first row (merging a prefix's words) is paid once. The whole library is one rowid range, so its search opens one cursor; a scope opens one per bucket and run. Library order merges one cursor per bucket.
- **The last 256 rankings are kept** (up to 18 KB each), so the next page of a search, a third of the requests, is a lookup (2 ms) instead of the same search again. A ranking cut short by time depends on the load, and is kept for a minute only.
- **Searches run a few at a time** (one slot per core): each verifies on every core, so more at once only make all of them slower. One that finds no slot within a second is `search_busy` with `Retry-After: 1`; a page of a cached ranking needs no slot.
- **Score** (`search.Score`), per clause BM25-style: idf × kind weight (exact 1, prefix 0.85, form 0.6) × saturated term frequency (k1 = 1.2, b = 0.3: at 0.75 short quotes and bibliographies beat the Mishnah they quote). Proximity: with several clauses, half their idf divided by 1 + the extra words in the shortest window holding all of them. Priors multiply: × (1 + 0.3 · ln(1 + the segment's links)), and × 1.5 for a text. The server counts each slot's links at startup (`[]uint16` per book).
- `order=library` merges the buckets back into library order, in two tiers like the phone.

#### 6.6.4 Requests
`/v1/search?q=&lang=&book=&category=&limit=20&cursor=` (limit at most 50):
- `lang` defaults to `he` when the query has Hebrew letters.
- `book=` and `category=` repeat; the scope is their union (`?category=Mishnah&category=Tanakh/Torah&book=Rashi on Genesis`). Repeated parameters, not commas, because titles have commas. An unknown name is `not_found`.
- `expand=0` (exact only), `forms=all`, `drop=<form>` (repeatable; forms the user turned off), `order=library`.
- Response: `{"lang","hits":[{ref,human,he_ref,book,snippet,match}],"forms":{"<word>":["<form>",…]},"total","next"}`. Snippets are the original text without tags, cut to 40 words around the first match, with matching words in `<b>`. The cursor is `r<offset base 36>` for ranked results, the last place (prefixed `2.` in tier 2) for library order.

`/v1/complete?q=&limit=` returns `{"items":[{kind,ref,title,he,book}]}`: the query as a ref first when it parses as one below the book level, then books whose title (en, he or alternate) starts with the query, then books with a title word starting with it ("Orach" → Shulchan Arukh, Orach Chayim); primary titles rank above alternate ones, then TOC order. Then up to 20 `"section"` items: named places in books, from the schemas (named nodes with text) and the alt structures, with a parasha's seven refs as its aliyot (Rishon … Shvi'i, ראשון … שביעי) and a parasha named "Parashat X"/"פרשת X". Each query word must start a word of the place's own name or of a name above it (its parents, its book's titles), and at least one must be in its own name, so "סידור אשכנז מנחה" finds that siddur's Minchah, "בראשית ראשון" the first aliyah of Bereshit, and "Genesis" alone no section. They rank by how few words of their own name the query leaves out, then by how near the names matched above them are, then texts before commentaries, TOC order and depth; one book gives at most 3 while other books match. `title`/`he` are the path ("Siddur Ashkenaz - Weekday - Minchah"), `ref` opens it. Some 40,000 places in the full library. Nothing is scanned: the titles are kept as the sorted suffixes that start at each of their words, so one binary search finds the titles with the query at their start or at the start of a later word; the places are found through the sorted words of their own names, and the best twenty come off a heap. A query takes 5–90 µs, and 0.5–2 ms for a single letter that starts tens of thousands of names (it was 4–9 ms for every query when each one read every title and place). `BenchmarkComplete` measures it on a full build.

#### 6.6.5 Quality and latency
- **Test set:** `internal/search/testdata/queries.tsv`: a query, its parameters, refs that must be in the top 20, and refs that must not match. `SEFARIA_CORPUS=<corpus root> go test ./internal/api -run TestQueries` runs it on a full build; lines starting with `!` are known gaps, reported without failing. 59 lines, all pass; 2 known gaps (full against defective spelling: שיעור / שִׁעוּר). It's a first draft written from memory and still needs checking by hand.
- **Latency** (40 queries × category filters, 30% second pages, 8 concurrent clients, warm cache):

  | Order | All cores p50 / p95 / p99 | 2 cores (`GOMAXPROCS=2`) p50 / p95 / p99 |
  |---|---|---|
  | Ranked | 33 / 84 / 116 ms | 87 / **200** / 263 ms |
  | Library | 7 / 25 / 64 ms | 7 / 25 / 64 ms |

  A single ranked query takes 40–120 ms on 2 cores; a phrase of very common words (`"אם אין אני לי מי לי"`) about 450 ms, which is FTS5's own cost. On a 2-vCPU VPS, 8 concurrent ranked searches exceed the 150 ms p95: options were a bigger VPS, a lower budget, or caching candidate lists for later pages (30% of requests). The rankings are cached now and searches take turns (§6.6.3); this table was measured before both and hasn't been measured again.
- **Known weaknesses** (ROADMAP lists the work): abbreviations collide with words (`ר"ע` → `רע`); `ה'` doesn't match `יהוה`; no spelling variants (full and defective Hebrew, `Shabbat`/`Sabbath`); introductions and bibliographies rank high.

### 6.7 Calendar
- The `calendar` step reads the dump's schedules and resolves every ref against the build's catalog into `calendar.json`: per schedule `{id, title{en,he}, kind, entries:[{date, diaspora?, display{en,he}, refs, aliyot?, haftarot?, note?}]}`, each ref as `{ref, human, he_ref, book}`. 54,916 entries, 18 MB. The server refuses a calendar from another build and keeps entries as raw JSON until a day asks for them (20 MB of heap).
- Schedules, in response order: `parashat_hashavua` (one entry per Shabbat or holiday reading, for Israel and for the diaspora), `daf_yomi`, `mishnah_yomit`, `rambam_1`, `rambam_3`, `halakhah_yomit`, `arukh_hashulchan`, `tanakh_yomi`, `yerushalmi_yomi`, `tanya_yomi`, `tikkunei_zohar`, `daf_a_week`. Coverage ends where Sefaria's data does (Daf Yomi in June 2027, Tikkunei Zohar in 2024); a schedule with no entry for the day is left out.
- Kinds: `daily` (the entry dated that day), `week_ahead` (the parasha: the first reading on or after the day, within 6 days, for the right side of `diaspora`) and `week_behind` (Daf a Week: the week that began the last Sunday).
- Ref fixes, since the schedules were written against other editions: a Daf Yomi entry ("Berakhot 2") is the whole daf `2a-2b`, or only the amud that exists on a tractate's first or last daf; Shekalim maps through the Jerusalem Talmud's "Daf Yomi" alt structure; a range past the text is cut back. Placeholders (`Numbers 29:x`) are dropped. Display names: the dump's `displayValue`, else the parasha's Hebrew term, the daf as "Bekhorot 24" / "בכורות כד", else the human ref.
- `GET /v1/calendar?date=YYYY-MM-DD&diaspora=1&custom=ashkenazi` returns `{date, diaspora, custom, items:[{id, title, display, date?, note?, ref, human, he_ref, book, refs?, aliyot?}]}`. The date is required, because "today" depends on the reader's time zone and the response must be a function of the URL. `diaspora=0` is Israel. `custom` (`ashkenazi` or `sephardi`) picks the haftarah, which comes as its own item (`haftarah`) after the parasha. An item's `date` is set when it isn't the day asked (the coming Shabbat).

## 7. Library files (offline)

The `library` step writes `<build>/library/`: the files a phone downloads to read, link and search books offline. The server keeps text uncompressed and response-ready; the phone keeps this compressed copy and inflates only what it reads.

### 7.1 Files
- **Book file** (`<sha256>.sfb`, one per book): `"SFB1"`, header length (uint32 LE), JSON header, then zlib blocks. The header has the book's titles, the dictionary it needs, the metadata block (the `/v1/books` response) and, per default version, its blocks as `[first slot, offset, length]`. A block inflates to whole lines, one per slot, about 64 KB of text (a longer segment gets a block of its own).
- **Dictionary** (`<sha256>.dict`): one 32 KB zlib preset dictionary, trained once and kept in the corpus root (`library.dict`). Every book file depends on it, so retraining turns an update into a full download. It matters for small books (half are under one block); on 64 KB blocks it gains little (27.1% → 26.2% of raw).
- **Links file** (`<sha256>.sfl`, one for the library, since a link joins two books; an optional download): `"SFL1"`, header length, JSON header (link types, top TOC categories, and per book its title, the book file its records belong to, and two spans), then per book a zlib entry (titles, categories, dependence, collective title, schema: enough to group links and format refs into books that aren't downloaded) and its records as zlib-compressed uvarint columns.
- **Forms table** (`<sha256>.sff`): `hebrew_forms.tsv`, zlib-compressed (0.96 MB).
- **Word filters** (`<sha256>.sfw`, one for the library, an optional download): which words each book lacks, so an offline search can skip it without opening its index (§7.3).
- **`manifest.json`**, served as `/v1/library`: `{"format","build_id","norm","dict":{file,bytes},"books":[{book,he,file,bytes,index,index_bytes}],"links":{…},"forms":{…},"filters":{…}}`. `norm` is `search.NormalizeVersion` of the index files and word filters: an app with another normaliser doesn't download them. Its ETag is its own checksum (also `library` in `/v1/manifest`), not the build id: the library step can run again on a build, and an app must then see the new listing. The server reads it once, at load.

**Nothing build-specific is in a book file**, so an unchanged book keeps its bytes and name across builds, and an update downloads only books whose name changed. (For this reason `/v1/books` no longer depends on the links layout.)

### 7.2 Book index files
`<sha256>.sfi` next to each book file, downloaded with it, for offline search.
- Layout: `"SFI1"`, header length, JSON header (book, the `.sfb` it was built from, normaliser version `search.NormalizeVersion`, and per text its word count, hash bits, block count and three spans), then per default version three **uncompressed** parts, so a lookup reads only what it needs:
  - **Skip table:** every 256 words, the group's first hash, then bit offsets into the hashes and postings.
  - **Hashes:** the book's distinct words, as hashes, sorted. FNV-1a 64 of the token, then murmur3's 64-bit finaliser (FNV alone left the top bits nearly equal for short words). Only the top ⌈log₂ words⌉ + 8 bits are kept, stored as Golomb–Rice gaps (k = 8).
  - **Postings:** per word, its block count (Elias gamma), its first block (⌈log₂ blocks⌉ bits), then gaps (gamma).
- A lookup binary-searches the skip table and decodes at most 256 hashes and postings. A false match (about 1 in 256 lookups of an absent word) costs one extra block, never a wrong hit.
- Blocks, not segments: segment postings were 2.5 times the size, and verifying a 64 KB block takes about 1 ms.
- Hashes, not ids into a shared word list, so an index depends only on its book and the normaliser and keeps its name across builds. A new normaliser changes every index file, but not the books.

### 7.3 Word filters
`<sha256>.sfw`, listed in the manifest as `filters`, an optional download in the app (APP_SPEC §6.5).
- **What it holds:** per book, in manifest order (the offline search order), a binary fuse filter (Graf and Lemire 2022, 8-bit fingerprints) of the full 64-bit `Hash` of every distinct word of its texts, both languages. A filter answers "may this word be in the book?". It never says no for a word the book has, and says yes for about 1 absent word in 256. A query word is checked by reading 3 bytes, which sit within 3 consecutive segments of its filter, so usually one page.
- **Layout** (little-endian): `"SFW1"`, then uint32s: format, `search.NormalizeVersion`, book count, group size, group count. Then a 56-byte entry per book: its `.sfb`'s sha256, seed (uint64), fingerprints offset, segment length and segment count (uint32 each), 4 zero bytes. Then the fingerprints, `(segment count + 2) × segment length` bytes a filter. The file is meant to be memory-mapped and read in place.
- **Use offline:** before opening a book's index, check every clause (the word or any of its forms) against the book's filter, and skip the book if one clause fails. Results are identical, because a book holding the words always passes. A filter covers only the book file it names: a book downloaded from an older build is never skipped. (`word*` has no filter path; the app searches it online only.)
- **Group filters** (one filter of the words of each run of N books, checked first) are in the format but not built (group size 0). Measured on build 2025-09-21 (`TestLibraryFilters`, laptop, warm), they make the file larger and save only microseconds:

  | Group | File | No-hit word: checks / 4 KB pages read / books left |
  |---|---|---|
  | none | 51.8 MB | 6,504 / 5,604 / 16 |
  | 25 | 69.7 MB | 311 / 479 / 0 |
  | 100 | 62.2 MB | 66 / 146 / 0 |
  | 500 | 57.1 MB | 14 / 37 / 0 |

  The whole pass over 6,504 books takes 28 µs for a word with no hits, 48 µs for `אמר`, and 132 µs for `"אם אין אני לי מי לי"`. Groups help only cold, first-search page reads, and only for rare words.
- **What it saves:** a word with no hits leaves 16 books to look up instead of 6,504 (Go, warm: 865 ms of index lookups become under 1 ms). A word in a few books leaves 20–35. It saves nothing for common words or phrases of common words (3,941 books hold all six words of `"אם אין אני לי מי לי"`), and nothing for `word*`.
- **Building:** reading back the library's books takes 7 s, and building the filters 1 s.

### 7.4 Sizes and serving
- Build 2025-09-21: 6,504 books in 752.9 MB (26.3% of 2,862 MB of default text), index files 109.6 MB (14.6% of the books), links file 19.8 MB (6.63 M records), forms 0.96 MB, word filters 51.8 MB, dictionary 32 KB.
- `GET /v1/library/{file}` serves `.sfb`, `.sfi`, `.sfl`, `.sff`, `.sfw` and `.dict` with `Cache-Control: public, max-age=31536000, immutable` and `Range`, so a CDN can serve them unchanged. The name is the checksum.
- **Codec: zlib.** Android inflates it with no extra library. zstd with a trained dictionary would be 660 MB instead of 753 MB at the same speed, but needs a library on every platform, and zlib's preset dictionary isn't in Apple's Compression framework, .NET or browsers either: an iOS or desktop port would link libz or drop the dictionary (about 776 MB). Decide before release, since a new codec renames every file and every user downloads their library again.
- Not yet: a signed manifest, sharing books between phones, versions other than the defaults.

## 8. Operations
- **Run:** `sefaria-server -corpus ../corpus -addr :8080` serves the build `CURRENT` points to. Flags: `-tls-cert`, `-tls-key`, `-rate-limit` (requests a second per client; 0 turns it off for load tests), `-proxies` (reverse proxies in front: 1 behind Caddy, 2 with a CDN before it, 0 for none).
- **Updates:** no hot reload. Run `sefaria-build` on a new dump (it moves `CURRENT` when the check passes), then restart; startup takes about a second and the server is stateless. On SIGTERM or SIGINT it stops accepting, lets the requests in flight finish (up to 10 s) and exits, so a restart drops nothing. The ETag changes with the build; library files of unchanged books keep their names.
- **Abuse protection:** a per-client token bucket (5 requests/s, burst 30) on `/v1/search`, `/v1/links?with_text=1` and `/v1/text?full=1`. A client is an IPv4 address or an IPv6 /64. Behind proxies it is the address the outermost one saw: with `-proxies n`, the nth from the end of `X-Forwarded-For` (anything before it came from the client). Queries and refs have a size limit (§6.1), and searches a concurrency limit (§6.6.3).
- **Assertions:** the code states what it assumes about its state and data with `assert.That` (`internal/assert`); a failed one panics with its message. They are in every build except `go build -tags release`, which compiles them out. The server logs `assertions=true|false` at start.
- **Logs:** one structured line per request (slog: protocol, path, status, ms).
- **Planned deploy:** one VPS (2 vCPU / 4 GB / 40 GB SSD) with systemd and Caddy (TLS, HTTP/3); optionally a CDN in front, since everything is cacheable. Not done yet.

## 9. Testing
- **Refs:** `vectors.tsv` round trips (canonical ↔ human ↔ Hebrew) on the fixture catalog, shared with the app.
- **Assertions** (§8) run in every test and in the check step, on the whole build: slot layouts, text offsets, link records in order and in range, rowids, index blocks, filters holding their own keys.
- **Fuzzing:** `go test ./internal/ref -fuzz FuzzParse` and `./internal/search -fuzz FuzzQuery`: no input may panic, an accepted ref must format and parse back to the same slots, and a normalised query must be what the index expects.
- **The check step** on every build: every book has a default version, every version has one line per slot, no ref contains `default`; golden refs (`Genesis.1`, `Genesis.1.30-2.2`, `Berakhot.2a`, `Shulchan_Arukh,_Orach_Chayim.1.1`, a default-node commentary, a complex book's introduction, a Talmud range across dafim, …) parse to the expected segment count and contain expected text; and every library file is read back: each book's text line by line against the corpus, each book's link records against `links.bin`, every index word found in its block, and the forms table equal to the TSV.
- **API:** handler tests on a small fixture corpus (`internal/api`), including HTTP/2 over TLS and h2c, ETags, errors, calendar, search, links and `toc.sqlite`.
- **Server–app contract:** `TestLibrary` writes the app's library fixture (the fixture corpus's library files and that server's responses); the app's `LibraryTest` checks that its offline answers equal them. Shared vector files: `vectors.tsv`, `fixture_catalog.json`, `normalize.tsv`, `match.tsv`, `forms.tsv`, `toc_schema.sql`.
- **Search quality:** `TestQueries` (§6.6.5). Benchmarks: `internal/search/bench_test.go`.

## 10. Licensing
Each version carries `license` and `source`; the app shows them on the book page. `-exclude-license` can leave out versions by license (for example `CC-BY-NC`) if the distribution model requires it. Sefaria is a trademark, so the app needs another name before it's published.
