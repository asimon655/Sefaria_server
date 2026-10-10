# Assessment of the Current Work

_Date: 2026-10-09. Scope: `~/Code/sefaria_server`, `/Volumes/KINGSTON/sefaria_data`, `~/AndroidStudioProjects/Sefaria`._

## TL;DR

The core idea is right and worth keeping. **Store all text as one contiguous byte stream, so any node (book, chapter, daf, range) is a `[start, end)` slice that can be served with no parsing or copying.** That is what makes the server fast.

The proposals are **not complete yet**. They describe how to lay out *Hebrew text of one version*. They do not specify:

1. a **reference (ref) model**: grammar, address types, Hebrew refs, ranges, and the `default` node;
2. **versions and languages**: which version is canonical, English text, licenses;
3. **links/commentary**: the export uses a different ref format than the store;
4. the **API contract** between server and app;
5. **search**, **offline packs**, **TOC ordering**, **alt structures** (parashot), **data refresh**, and **validation**.

The current data on the drive has correctness bugs caused by the first two gaps (details below).

---

## 1. What exists

### Data (`/Volumes/KINGSTON/sefaria_data`)

| File | Size | Format | Produced by |
|---|---|---|---|
| `dump/sefaria/*.bson` | ~9 GB | MongoDB dump. Main collections: `texts` 3.5 GB, `links` 1.6 GB, `index` 23 MB, plus `category`, `term`, `lexicon_entry`, `topics`, and the calendars (`dafyomi`, `parshiot`, `daily_*`, ...) | Sefaria |
| `index.txt` | 3.5 MB, 6,577 lines | `titleEn@titleHe@descEn@descHe@cat1,cat2` | `old_proposal.py::traverseIndex` |
| `text.txt` | 3.0 GB, 3.8 M lines | `Ref.With.Dots@<html text>` | earlier variant of `old_proposal.py::traverseText` |
| `schema.txt` | 75 MB, 1.1 M lines | `Ref@sub1,sub2,...@byteStart,byteEnd` | same |

Sample:
```
Yoma.2a.1@מתני׳ <big><strong>שבעת</strong></big> ימים קודם יום הכפורים ...
Genesis.1@1,2,3,...,31@115204235,115212072
Ohr LaYesharim on Jerusalem Talmud Yoma.default.8.7.1@<big><strong>משנה</strong></big><br>...
```

Local repo extras: `links.txt` (1.4 M lines, `fromRef@toRef, toRef, ...` in Sefaria's human ref format, from `Sefaria-Export/links/merged.csv`), `schema.txt` (an older count-based schema), `middot.json`, `index.json` (index.bson as JSON), and `texts/*.txt` (Torah test files).

### Proposals

| File | Idea | Verdict |
|---|---|---|
| `new proposal` (text) | A push/pop (`>`/`<`) nested stream; per-book `meta`/`schema`/`hebrew`/`english` files; `@`-CSVs; a runtime alt-title map; "links as alt titles" | Good ideas (per-book split, an alt-title map, offsets that allow ranges). Open questions are left open ("one per book or per version???", "map separately per version???"). |
| `new_proposal.py` | Streams the nested `>`/`<` format with no schema | Superseded. Without the schema you can't produce correct refs (Talmud daf, `default` nodes, named nodes). **Drop it.** |
| `old_proposal.py` | Flat `ref@text` + schema with byte offsets; alt-title normalisation; daf conversion; `index.txt` | **This produced the data on the drive.** The offset idea is the keeper. The text pass walks the raw `chapter` keys instead of the schema, which leaks `default` into refs. |
| `simpler_proposal.py` | Walks the **text and schema trees together**, handles `default`, converts by address type, compresses `1..n` into a count | **The best traversal.** Unfinished: `index.csv` is opened but never written, subrefs are written as a Python `str(list)`, there are no offsets, and the output is Hebrew-primary only. |

### Server prototypes (Go)

| Package | Approach | Notes |
|---|---|---|
| `kv/` | Badger KV with zero-padded keys and prefix iteration | Heavy dependency, a write-amplified copy of the data, and padded keys that don't match real refs. Drop it. |
| `data_index/` | `bytes.Index` over an embedded file | O(n) per request. A useful baseline only. |
| `data_map/` (**current**) | Reads `text.txt` into RAM, builds `map[string][]byte` with 4.2 M entries (one per segment plus one per schema node, each pointing into the text buffer), serves ranges with `unsafe` pointer arithmetic, fasthttp + compression | Fast lookups, but see the problems below. |

### Android app (`org.asimon.sefaria`)

Solid skeleton: Compose + Material 3, Hilt, a repository pattern (Network/Cache/Download data sources), Paging 3, type-safe routes (partly), and kotlinx.serialization. Screens: Home (book list), Book (paged reader). Search, Account and Saved are placeholders.

---

## 2. Data problems (verified)

1. **Several versions are collapsed into one keyspace.** The `isPrimary && language == 'he'` filter lets through more than one version per book. `text.txt` has **297,433 duplicated refs** (Zohar, Torah Temimah, Shulchan Arukh HaRav, many Bavli tractates, and more). `schema.txt` has **6 different `Genesis@` rows**, and the last one is a partial version that has only chapter 1 (`Genesis@1@2885408682,2885417050`). Because `data_map` is last-write-wins, **`GET /Genesis` returns that one-chapter version**, and `Genesis.1.1` resolves to whichever version was loaded last.
2. **`default` leaks into refs.** There are 621,589 refs like `X.default.8.7.1`. Sefaria (and users) write this as `X 8:7:1`.
3. **The `@` separator collides with content.** 341 text lines contain an extra `@`, so naive `split('@')` breaks. The same risk applies to `,` in subref lists. Titles with commas already exist (`Shulchan Arukh, Orach Chayim`).
4. **There are two incompatible ref formats.** The store uses `Shulchan Arukh, Orach Chayim.1.1`. `links.txt` uses Sefaria's human form (`Shulchan Arukh, Orach Chayim 75:2`, `Ketubot 72a:9-72b:3`). There is no parser that maps one to the other, so links can't be joined to text. Some link refs are odd (`Nedarim 37` for a Talmud tractate) and need validation.
5. **There is no English and no version metadata.** `versionTitle`, `license`, `versionSource` and `priority` are dropped. **License data is a legal requirement:** Sefaria texts mix public domain, CC-BY, CC-BY-SA and **CC-BY-NC**, and you must attribute them and respect NC terms if the app is ever monetised.
6. **There is no TOC order or hierarchy.** `index.txt` is flat and alphabetical-ish. The app bundles a 7.4 MB `tableofcontent.json` from Sefaria's API instead, so two sources of truth will drift.
7. **There are no alt structures.** Parashot, Mishneh Torah books, and similar are in `index.alt_structs` but aren't extracted.
8. **Content is raw HTML** (`<big>`, `<strong>`, `<br>`, `<span class="mam-spi-pe">`, footnote `<sup>/<i class="footnote">` in English). That's fine, but the allowed tag set must be defined for the client renderer.
9. **The builder isn't reproducible.** Output depends on which script variant ran, and the code that produced `text.txt` is commented out in `old_proposal.py`. There are no tests or validation report.

## 3. Server problems

1. **Not lean.** It loads 3 GB into RAM plus a 4.2 M-key Go map (key strings, map buckets and slice headers, an estimated ~0.5 GB overhead), so about **3.5 GB resident** and a slow start from a USB drive. With `mmap` and a compact offset index the same lookups need **tens of MB of RSS** and start in milliseconds.
2. **Text and schema share one keyspace.** `Genesis.1` returns text, and there's no way to ask for a node's structure. **The app calls `/schema.{ref}`, which the server doesn't serve** (that code is commented out).
3. **Errors return HTTP 200** with a `not found ref: X` body. The app checks for 404, which never happens.
4. **There's no API contract.** It mixes a newline-separated, `\n\r`-terminated text body, multiple refs per path (`/a/b`), and no `Content-Type`, versioning, ETag or caching headers.
5. **Range handling** (`SliceFromTo`) depends on file layout and permits cross-book or cross-version ranges. Ranges should be resolved in *segment index space*, not pointer space.
6. **Paths are hardcoded** (`/Volumes/KINGSTON/...`), `server.go` uses an interactive stdin menu, and `go.mod` marks every dependency `// indirect`.
7. fasthttp has **no HTTP/2**. Mobile clients benefit from HTTP/2 multiplexing (TOC, text and links in parallel over one connection). The real speed comes from the storage layout, not the HTTP library.

## 4. Android app problems

| # | Issue | Where |
|---|---|---|
| 1 | `alias(libs.plugins.kotlin.serialization)` is used, but the `[plugins]` table in `libs.versions.toml` doesn't declare it, so the **Gradle sync fails** | `app/build.gradle.kts`, `gradle/libs.versions.toml` |
| 2 | `import android.R.attr.level` is used as the indent level: `padding(start = (30 * level).dp)`. `level` is a framework resource ID (a ~16.8 M int), so the padding is enormous | `screens/HomeScreen.kt` |
| 3 | `getSchema` requests `/schema.$ref`, which the server doesn't serve | `OkHttpNetworkDataSource.kt` |
| 4 | Throws `kotlin.Error` on 404, but `TextPagingSource` catches only `Exception`, so an **app crash** instead of an error state | `OkHttpNetworkDataSource.kt`, `TextPagingSource.kt` |
| 5 | Hardcoded `http://localhost:8080`. On the emulator that's the emulator itself; you need `10.0.2.2` or `adb reverse`. The URL should be configurable | `OkHttpNetworkDataSource.kt` |
| 6 | `FileCacheKv` uses `writeUTF`, which is limited to 65,535 bytes (Hebrew is 2–3 B/char, so large chapters or dafs throw). `removeEntryByOffset` drops the rest of the bucket chain when removing the head. On reload it recomputes keys with `mostCommonKey`, which can differ from the key used in `put` (for example, single-segment chapters). It isn't thread-safe | `data/Utils.kt` |
| 7 | `FileDownloadDataSource.putText` loops forever: `content.indexOf('\n')` ignores `cursor`, and `cursor` never advances past the newline. The `get*` methods are `TODO()` | `data/download/FileDownloadDataSource.kt` |
| 8 | DI binds `NetworkOnlyDataRepository`, so the cache layer is never used | `data/di/DataModule.kt` |
| 9 | Paging is forward-only (`prevKey = null`, `getRefreshKey = null`). You can't open at chapter 17 and scroll up | `TextPagingSource.kt` |
| 10 | Global `LayoutDirection.Rtl` is forced for the whole app, instead of following the locale and setting direction per text block | `MainActivity.kt` |
| 11 | `AnnotatedString.fromHtml` runs on every recomposition of every line | `BookScreen.kt` |
| 12 | Routes mix string constants and `@Serializable` classes. The "Saved" tab uses a shopping-cart icon | `Routes.kt`, `MainActivity.kt` |

---

## 5. Is the proposal complete? What's missing

| Area | Status | Needed |
|---|---|---|
| Text layout (contiguous bytes + offsets) | ✅ good idea | Make it per-version, segment-indexed and `mmap`ed |
| Schema / structure | 🟡 partial | A node tree with en/he titles, address types, section names, a `default` flag, and segment ranges |
| Ref model | ❌ missing | A formal grammar (URL form + human form + Hebrew form), ranges, address-type conversions, alt titles, and Hebrew numerals |
| Versions / languages | ❌ missing | A version table, default-version selection, English, license and attribution, and a merge policy |
| TOC / categories | 🟡 partial | An ordered category tree from `category.bson` + `index.order`, with en/he names and short descriptions |
| Alt structures | ❌ missing | Parashot, etc. |
| Links / connections | 🟡 raw data only | Normalised to segment intervals, typed (commentary, quotation, ...), queryable by range |
| Search | ❌ missing | Ref-jump (title + ref parser) and full-text with Hebrew normalisation (niqqud and cantillation stripping) |
| Offline | 🟡 started (buggy) | A per-book pack format that the server produces and the app consumes as-is |
| API contract | ❌ missing | Versioned, typed, cacheable endpoints with error semantics |
| User data | ❌ missing | Bookmarks, history, notes, reading position (local-first) |
| Calendars | ❌ missing (data available) | Daf Yomi, parasha, daily Mishnah/Rambam, etc. |
| Data refresh | ❌ missing | A reproducible build from a dump, with a validation report and build ID |
| Testing / validation | ❌ missing | Golden refs, round-trip ref parse/format, a corpus integrity report, benchmarks |
| Deployment | ❌ missing | Hosting, TLS, CDN/caching, monitoring |

## 6. Recommendations (carried into the specs)

1. **Converge the builder** on `simpler_proposal.py`'s schema-driven traversal plus `old_proposal.py`'s byte offsets. Rewrite it as one reproducible Go command (`sefaria-build`) so the ref parser is shared with the server. Delete the `>`/`<` format and the `kv/` and `data_index/` prototypes once the new path works.
2. **Use binary, offset-indexed files instead of `@`-text.** Text bytes stay contiguous (your idea), but the index becomes fixed-width arrays, and the server `mmap`s everything.
3. **Make versions first-class.** Store every Hebrew and English version separately, choose a default per language explicitly, and keep license metadata.
4. **Write one ref parser** (Go on the server, a port or shared test vectors on Kotlin) and push *all* refs through it: text keys, links, search jumps and deep links.
5. **Use JSON over HTTP/2** (Go `net/http`) with strong ETags tied to the build ID. Precompress the hot payloads.
6. **On Android, replace the custom KV with Room (SQLite).** The same SQLite schema serves as the response cache, the downloaded-book store and offline full-text search (FTS). The server builder emits per-book `.sqlite` packs in that schema.
7. **Keep user data local-first** (bookmarks, history, notes in Room) so the server stays stateless and lean. Add sync later only if needed.

See [SERVER_SPEC.md](SERVER_SPEC.md), [APP_SPEC.md](APP_SPEC.md), and [ROADMAP.md](ROADMAP.md).
