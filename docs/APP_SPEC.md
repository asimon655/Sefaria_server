# Android App Specification — v1

_Status: draft for review. Companion docs: [ASSESSMENT.md](ASSESSMENT.md), [SERVER_SPEC.md](SERVER_SPEC.md), [ROADMAP.md](ROADMAP.md)._

## 1. Product goals
- A **fast, native reader** for the Jewish library: open any text within two taps or one search.
- **Offline-first:** everything you've read stays available, and whole books can be downloaded.
- **Hebrew-first, bilingual:** Hebrew, English, or side-by-side and stacked layouts, with correct RTL.
- **Study tools:** connections (commentaries and cross-references), bookmarks, history, notes, and daily learning.
- **Lean:** APK under 10 MB, cold start under 1 s on a mid-range device, smooth scrolling at 60/120 Hz.

**Non-goals (v1):** accounts or sync, source sheets, social features, audio, and a tablet-specific design beyond the two-pane reader.

## 2. Tech stack

| Concern | Choice | Notes |
|---|---|---|
| Language / UI | Kotlin, Jetpack Compose, Material 3 | Already in place |
| DI | Hilt | Already in place |
| Navigation | Navigation Compose with **type-safe `@Serializable` routes only** | Replace the string routes |
| Async | Coroutines + Flow | |
| Network | OkHttp 5 + kotlinx.serialization (JSON), HTTP/2 | Base URL from config, ETag-aware cache interceptor |
| Local DB | **Room (SQLite)** with the bundled SQLite driver | Replaces `FileCacheKv`, `FileCache` and `FileDownloadDataSource`. Also used for user data |
| Preferences | DataStore (Proto or Preferences) | |
| Paging | Paging 3 with **bidirectional** keys and a `RemoteMediator` | |
| Background | WorkManager | Book downloads and cache trimming |
| Text rendering | A custom HTML subset → `AnnotatedString` parser that runs off the main thread | Replaces `fromHtml` during composition |
| Testing | JUnit, kotlinx-coroutines-test, Turbine, Compose UI tests, MockWebServer | |
| Quality | Baseline profiles + Macrobenchmark | Startup and scroll |

Module layout: start as a single `:app` module with clean packages, and split later if build times call for it.
```
org.asimon.sefaria
  core/ref        Ref model + parser/formatter (mirrors server internal/ref; shares test vectors)
  core/text       HTML-subset → AnnotatedString, Hebrew utils (gematria, niqqud stripping)
  data/remote     Api (OkHttp), DTOs
  data/local      Room DB, DAOs, library files (BookFile, LibraryStore)
  data/repo       Repositories (single source of truth = Room)
  feature/library, feature/book, feature/reader, feature/connections,
  feature/search, feature/saved, feature/settings, feature/today
  ui/theme, ui/components
```

## 3. Information architecture

Navigation (decided 2026-10-11): three destinations, **Home · Library · Saved**, as a bottom bar on screens narrower than 600 dp and a side rail on wider ones (tablets, phones in landscape), hidden in the reader. Home has the search field, "continue reading" and recently read books; it becomes the Today screen when `/v1/calendar` exists (Phase 7). The search field also heads the Library's top level, so there is no Search tab. Settings opens from Home's top bar.

Connections (decided 2026-10-11): tapping a segment opens its connections in a **split** below the text on phones (drag the handle to resize) or a **side pane** next to it on screens 600 dp and wider. While open, the panel follows the reading: when a scroll ends, the first segment at the top becomes the selected one. The panel starts with one thin strip (the ref, the grabber that resizes the split, close), then notes and connections; Back closes it. Bookmark, copy and share live in the long-press selection bar (a selected range is bookmarked as a range). No bottom sheet for segments.

Connections panel content (decided 2026-10-11): category chips with counts at the top (filter, kept from verse to verse); **pinned commentators** (star a book; pins are by collective title, so "Rashi" stays pinned from Genesis to Exodus) show their text directly for every verse; then every book with its count. Tapping a book opens it full-panel, where **swiping** moves to the next or previous book in the list's order (pinned first, within the chip filter), so you pick where to start instead of swiping through books to reach it.

Themes (decided 2026-10-11): System, Light, Stone, Sepia, E-ink, Dark, Black; every theme sets all colour roles (no Material defaults). **Category colours**: one muted colour per top-level category, shown on library rows, connection chips and groups, and trail chips (black in E-ink).

Reader extras (decided 2026-10-11): text flow per line or as a paragraph (single-language layouts; tap selects the verse under the finger), long-press to select a range then tap to extend (copy/share with one citation, e.g. בראשית א:י-יד), pinch to resize text, keep screen on (display sheet), snap to verse while connections are open (display sheet, on by default; verse per line only: a scroll or a tap settles a verse 32 dp below the top (the previous verse's end stays in view) and the panel follows that verse; a verse taller than the text area scrolls freely until the next verse passes the middle, `feature/reader/Snap.kt`), and a first-run screen for interface language and text layout.

Source trail: opening a connection adds the selected segment to the new reader's trail, shown as chips under the top bar; tapping a chip returns to that step (popping the back stack when the trail's readers are below, otherwise opening it anew). History rows keep the trail (`history.trail`, Room v2), so Home and History resume a path with its trail.

```
Home    ─► Search field ─► Reader | Book TOC;  Continue reading / Recent ─► Reader
Library ─► (search field) Category ─► Book TOC ─► Reader ─┬─► Connections (split / side pane) ─► Reader (+ trail step)
                                                         ├─► Version picker
                                                         └─► Display settings
Saved   ─► Bookmarks | History | Downloads ─► Reader
Deep link  sefaria-app://ref/{ref}  and  https://<host>/r/{ref}  ─► Reader
```

## 4. Screens

### 4.1 Library
- The category tree from `/v1/toc`, kept in a file (`files/toc.bin`, §10a) and refreshed when the server's `build_id` changes. Delete the bundled 7.4 MB `tableofcontent.json` and ship a small gzipped snapshot for first launch, or none at all (show a skeleton instead).
- Category cards show the en/he name and a short description. Books show their title and short description, plus a "downloaded" badge.
- **Downloads from the list** (2026-10-14):
  - A book row has a download button. It shows queued, progress (tap to cancel), downloaded, update, or retry.
  - A category row has a "download all" button that asks first (number of books and size) and then shows how many are done.
  - The top bar offers the same for the whole level: the entire library at the top, the category inside one.
  - Downloads run three at a time; the rest wait as queued.
  - Rows sit 12 dp in from the screen's edges, so the category colour bar isn't flush with the edge.
- Content language follows the setting (he, en, or both).

### 4.2 Book TOC
- Header: title (he/en), categories, description, authors and date, and an expandable version list with licenses.
- Structure tab:
  - Jagged books: a grid of section numbers (chapters, simanim). Talmud uses a daf grid (`ב ג ד …` with amud a/b).
  - Complex books: an expandable tree of nodes (Introduction, Part 1, ...).
  - Alt structures as a second tab when present (for example **Parashot** for the Torah).
- Actions: Continue reading (last position), Download book (size shown), Bookmark.

### 4.3 Reader (the core screen)
- **Continuous, bidirectional scroll** across sections. It opens at any ref (for example `Genesis.17.5`) with that segment scrolled into view and highlighted, then pages forward and backward using `next`/`prev`.
- **Section headers** (`פרק יז` / `Chapter 17`, `דף ב עמוד א`) appear inline. A sticky header shows the current section.
- **Segment rows:** a segment number (gematria in Hebrew mode), the text, and a small link-count dot (the `link_counts` of the text response).
- **Layouts:** Hebrew only, English only, bilingual stacked, bilingual side-by-side (tablet/landscape). Alignment is free because slot `i` is the same ref in both languages (SERVER_SPEC §4.2).
- **Display options:** font size (pinch and slider), Hebrew font (bundled Taamey Frank / SBL Hebrew), toggles for niqqud and cantillation (stripped client-side with Unicode ranges), line spacing, and theme (light, sepia, dark).
- **Segment tap:** select the segment and open Connections. **Long press:** copy (with the ref citation), share, bookmark, add a note.
- **Version picker:** choose per language from the book's `versions`. Show the license and source.
- Remember the reading position per book (book + slot ref + scroll offset), and record history.
- **Two-pane:** on screens 600 dp or wider, Connections is a side pane instead of a bottom sheet.

### 4.4 Connections
- For the selected segment (or visible section): `/v1/links/{ref}` grouped by category (Commentary, Talmud, Halakhah, Midrash, ...) and then by book, with counts.
- Tap a book to show the linked texts inline (`with_text=1`). Tap a linked text to open it in the Reader, either pushing it onto the back stack or replacing the pane on tablets.
- Filter chips: by category, and "my downloaded books only" when offline.

### 4.5 Search
- One search field:
  1. **Ref detection.** If the input parses as a ref or title (`בראשית א`, `Ber 2a`, `Shulchan Arukh OC 1:1`), the top result is "Go to …". Parsing happens locally first (from the cached title table) and falls back to `/v1/resolve`.
  2. Autocomplete for titles (`/v1/complete`, cached recent results).
  3. Full-text results (`/v1/search`), with a scope of any books and categories and infinite scroll. When offline, search the downloaded books with their index files (Search v2 below).
- Keep recent searches.
- **Search v2** (built 2026-10-14, SERVER_SPEC §6.6a):
  - **Scope picker:** search all of the library or any mix of categories and books. A bottom sheet shows the TOC tree with a box per category and book (a category covers all of its books), a title filter, and shortcuts for the whole library and the downloaded books. "Search in this book" from the book page starts with that book. The scope shows as one chip ("Mishnah + Torah +2 more") and is sent as repeated `category=`/`book=`. Not yet: recent scopes.
  - **Forms:** Hebrew words also match their prefix forms (בשבת, השבת for שבת); the forms used show as chips under the field, and each can be turned off (`drop=`). An "all forms" toggle adds the other forms of the word (`forms=all`). Each hit marks how it matched (exact or a form).
  - **Online** results come ranked by the server.
  - **Offline**, results come in two tiers, each in library order: hits where every word matched exactly, then hits that needed a form. The forms table (`hebrew_forms.tsv`, inflated on the phone and read by binary search) and the books' index files (`.sfi`, downloaded with each book) find candidate blocks. Only those blocks are inflated and checked by the same matcher as the server (ported with shared vectors). A line says only downloaded books were searched.
  - **Parity:** for the books on the phone, offline hits are the server's hits with `order=library`, in the same order. The app's `LibraryTest` checks this on the test corpus for every query in the shared test set.
  - **Cost:** a query reads the forms table (a few binary searches), each scoped book's index (a few KB), and the candidate blocks (about 1 ms each). No index is loaded into memory between queries.

### 4.6 Today
Calendar items from `/v1/calendar` (Parashat HaShavua, Haftarah, Daf Yomi, Mishnah Yomit, Rambam, Halakhah Yomit, ...), with a diaspora/Israel setting. Tapping an item opens the Reader. Optional later: a home-screen widget.

Built (Phase 7): a "Today's learning" section on Home, below "continue reading" and above recently read books, one row per schedule (title, display name, special-Shabbat note). A tap opens the item's first ref in the Reader, highlighted. Settings has Israel/Diaspora (default: Israel when the device's region is IL) and the haftarah custom (Ashkenazi/Sephardi). `CalendarRepository` sends the device's local date and caches each day like other responses, and Home fetches the coming six days after today, so Today works offline for a week. Home reloads when the date changes (on resume) or the settings change.

### 4.7 Saved
Tabs: **Bookmarks** (ref, preview, date), **History** (by day), **Notes** (per segment, free text), and **Downloads** (size, version, update available, delete, total storage).

### 4.8 Settings
Interface language (he/en; follows the system by default), content language, theme, font and size, Israel/diaspora, cache size limit, server URL (debug builds), downloads over Wi-Fi only, and About (licenses, data attribution, build id).

## 5. Text rendering
- The HTML subset (SERVER_SPEC §6.3.1) is parsed into `AnnotatedString` by a small tokenizer, **in the repository layer on `Dispatchers.Default`**. The `UiSegment(ref, number, he: AnnotatedString?, en: AnnotatedString?)` model is precomputed, and composables never parse.
- `big` → 1.2em, `small` → 0.8em, `b/strong` → bold, `i/em` → italic, `br` → line break, `span.mam-spi-pe` / `mam-spi-samekh` (parasha breaks) → a styled marker. Footnotes (marker and body) are dropped: the server's build removes them (2026-10-14), and the parser drops them from texts cached or downloaded before.
- Bidi: set `TextDirection.Rtl` or `Ltr` per text block. Don't force `LayoutDirection.Rtl` on the whole app; follow the locale.
- Niqqud and cantillation toggles are applied during the parse, with the variants cached per segment.

## 6. Data layer

### 6.1 Principles
- **Room is the single source of truth.** The UI observes Room flows, and the network only fills Room.
- Every remote response is stored with its `build_id`. When `/v1/manifest` reports a new `build_id`, cached sections are treated as stale and revalidated lazily with ETag (a `304` costs only a few bytes).
- The API client returns typed results (`Result`/sealed errors) and never throws `kotlin.Error`. Errors map to UI states.

### 6.2 Database schema (also the offline pack schema)
```sql
-- catalog
toc(id INTEGER PK, json TEXT, build_id TEXT)
book(title TEXT PK, he TEXT, json TEXT, build_id TEXT, downloaded INTEGER)
version(id TEXT PK, book TEXT, lang TEXT, title TEXT, license TEXT, is_default INTEGER)
-- text (cache + downloaded packs share this shape)
section(book TEXT, ref TEXT, version_id TEXT, first INTEGER, segments_json TEXT,
        etag TEXT, fetched_at INTEGER, last_access INTEGER, pinned INTEGER,
        PRIMARY KEY(ref, version_id))
link_cache(ref TEXT PK, json TEXT, etag TEXT, fetched_at INTEGER)
-- user data (never evicted)
bookmark(id PK, ref TEXT, created_at INTEGER, note TEXT)
history(id PK, ref TEXT, book TEXT, visited_at INTEGER)
reading_position(book TEXT PK, ref TEXT, offset INTEGER, updated_at INTEGER)
note(id PK, ref TEXT, body TEXT, created_at INTEGER, updated_at INTEGER)
```
- **Cache eviction:** an LRU on `section.last_access` by total bytes (default 200 MB, configurable). `pinned = 1` (downloaded) rows are never evicted. A WorkManager job trims the cache daily, which removes the hand-rolled median-based shrink.
- **Packs** (superseded by library files, §10a): downloaded per book as `.sqlite.zst` from `/v1/packs`, verified by sha256, decompressed into `files/packs/<book>.sqlite`, and opened read-only. Repositories check `packs` first, then the cache, then the network.
- **Spike (Phase 0):** confirm that FTS5 is available with the bundled SQLite driver. If it isn't, use FTS4 for both packs and the server-side pack builder.

### 6.3 Repositories
```kotlin
interface LibraryRepository { fun toc(): Flow<Resource<Toc>>; fun book(title: String): Flow<Resource<BookMeta>> }
interface TextRepository {
    suspend fun section(ref: Ref, versions: VersionSelection): Resource<SectionText>
    fun pager(start: Ref, versions: VersionSelection): Flow<PagingData<ReaderItem>> // ReaderItem = Header | Segment
}
interface LinksRepository { suspend fun links(ref: Ref, withText: Boolean): Resource<Connections>; suspend fun counts(section: Ref): IntArray }
interface SearchRepository { suspend fun complete(q: String): Load<List<Completion>>; suspend fun page(q: String, filter: SearchFilter, cursor: String?): Load<SearchPage> }
interface CalendarRepository { suspend fun today(date: LocalDate, diaspora: Boolean): List<CalendarItem> }
interface UserDataRepository { /* bookmarks, history, notes, positions */ }
interface PackRepository { fun available(): Flow<List<PackInfo>>; fun download(book: String): Flow<DownloadState>; suspend fun delete(book: String) }
```

### 6.4 Reader paging
- Key = section ref. `load(Refresh)` loads the section that contains the target ref. `Append` uses `next` and `Prepend` uses `prev` (from the server response, or from the cached book schema when offline).
- `getRefreshKey` returns the section of the anchor item, so rotation or process death restores the position.
- Prefetch distance is one section in each direction. Items are `Header(sectionRef)` and `Segment(ref, …)` with stable keys.
- The initial scroll to the target segment happens once after the first refresh.

## 7. User data and privacy
Everything is local (Room). There's no analytics in v1, or at most opt-in crash reporting. Backup works with Android Auto Backup for the user-data tables only (the cache is excluded via `data_extraction_rules.xml`). An optional export/import of bookmarks and notes as JSON is a later addition.

## 8. Networking config
- `BuildConfig.API_BASE_URL`: debug builds use `http://10.0.2.2:8080` (emulator) or a value overridable in Settings; release builds use `https://…`.
- Cleartext traffic is allowed **only in debug** (a debug-only `network_security_config`).
- OkHttp: HTTP/2, a 10 MB disk cache for small JSON (toc, book meta), timeouts of 10 s connect and 20 s read, and retry with backoff for idempotent GETs.

## 9. Quality targets
| Metric | Target |
|---|---|
| Cold start to Library | < 1 s (mid-range, baseline profile) |
| Open cached chapter | < 100 ms to first segment |
| Open uncached chapter on 4G | < 400 ms p50 |
| Reader scroll | no janky frames > 1% (Macrobenchmark) |
| APK size | < 10 MB (fonts included) |
| Crash-free sessions | > 99.5% |

**Accessibility:** TalkBack labels (segment refs read aloud), dynamic font size, contrast ≥ 4.5:1, and touch targets ≥ 48 dp.

**Localization:** full Hebrew and English UI strings, with RTL handled by the platform.

## 10. Fixes required in the existing code (before building features)
1. Add `kotlin-serialization` to the `[plugins]` table in `libs.versions.toml`, so the Gradle sync passes.
2. Remove `import android.R.attr.level` in `HomeScreen.kt` (the indent is a resource ID). Replace it with real tree depth.
3. Replace `FileCacheKv`, `FileCache` and `FileDownloadDataSource` with Room (§6.2). The current code has the 64 KB `writeUTF` limit, the bucket-chain deletion bug and an infinite loop.
4. The network layer should return typed errors instead of `throw Error(...)`.
5. Make the base URL configurable. Don't use `localhost` on an emulator.
6. Make paging bidirectional, with a refresh key.
7. Parse HTML off the main thread and outside composition.
8. Use type-safe routes everywhere, replace the Account tab with Today, and give Saved a bookmark icon.
9. Remove the global RTL override.

## 10a. KISS deviations in v1 (Phase 3)
Choices that are simpler than the spec above; revisit only if a measurement asks for it.
- **One `cache` table** (key, json, etag, fetched_at, last_access) holds toc, book and section responses verbatim, keyed by request (`text:Genesis.1|he=d,en=d`), instead of separate `toc`/`book`/`version`/`section` tables. Offline packs (Phase 5) use their own schema anyway (SERVER_SPEC §7).
- **The reader keeps its own section window** in the view model instead of Paging 3. prev/next are computed from the book schema (`core/ref/Navigation.kt`), which matches the server (contract-tested), so paging works offline. `LazyColumn` keys keep the scroll position when sections are prepended.
- **Repositories return suspend results** (`Load`) for remote data; only user data (bookmarks, history, positions) are Room flows.
- **WorkManager** (2026-10-14), with Hilt's worker factory:
  - `MaintenanceWorker`, daily while the phone is idle and the battery isn't low: trims the cache (LRU by bytes, 200 MB), drops version 2's `cache` table (then `VACUUM`), deletes old pack files.
  - `DownloadWorker`, one unique worker (KEEP) started whenever a download is queued: a foreground `dataSync` worker with a progress notification ("3 of 12 books"). The downloads still run in `DownloadRepository` (its StateFlows drive the UI); the worker resumes the saved queue (`downloads.pending`) after the process ended, waits until the queue is done, and returns `retry` while network failures are pending, so it runs again on a connection (linear 30 s backoff). Android 12+ may refuse the foreground service from the background; then it runs as plain work. The notification permission (Android 13+) is asked once, at the first download.
- **Storage and startup** (2026-10-14):
  - **Two databases:** user data stays in `sefaria.db` (version 3). The response cache is `CacheDb` in the app's cache folder (`cacheDir/responses.db`), so "Clear cache" in the app's info empties it and the system may reclaim it. It is never migrated (destructive fallback). Cache reads and writes that fail (the folder emptied while the app runs) fall through to the network instead of failing the request.
  - **The category tree is a file,** not a cache row: `files/toc.bin`, written once per build in a small binary format (`data/local/TocFile.kt`: pre-order nodes, length-prefixed UTF-8 strings). It loads about 10× faster than decoding the 1.3 MB JSON (JVM, cold: 9.5 ms against 71 ms; interpreted: 71 against 838 ms). It is refetched with `If-None-Match` when the build changes, and served as is when offline.
  - **Nothing waits on the main thread:** `App` injects its singletons lazily and builds them off the main thread. Only the build id is fetched at once. WorkManager is scheduled once the first frame is drawn and the main thread is idle, and a download worker that starts in a process launched for a screen waits 2 s more (`Startup.settled`).
- **Navigation bar:** the floating bar is gone; a setting turns the tab labels off, which also makes the bottom bar 56 dp tall instead of 80 dp.
- **Search** (Phase 6): the field asks `/v1/complete` as you type (debounced) and lists "Go to <ref>" when the query parses as one, matching books, and "Search texts for …", which opens the results screen (`SearchRoute`). The keyboard's search key opens the ref if there is one, else the results. Results come in reading order (SERVER_SPEC §6.6) with infinite scroll, Hebrew/English chips (the language defaults to the query's script) and top-level category chips; there's no local ref parsing yet (completion needs the network) and no recent-searches list. **Offline**, when `/v1/search` fails with a network error, `SearchRepository` searches the downloaded books' packs instead, in TOC order, with the server's normaliser and query syntax ported to Kotlin (`core/text/SearchText.kt`, checked against the shared `normalize.tsv` vectors), and builds snippets from the stored section responses; a line says only downloaded books were searched. The Today tab waits for `/v1/calendar` (Phase 7).
- **Text is always fetched in both languages**, so switching layout needs no request.
- **Interface language** (2026-10-11): English and Hebrew string resources; the app follows the device language, and Android 13+ users can pick a per-app language in system settings (`localeConfig`). Settings has an in-app picker (Device / English / עברית): LocaleManager on Android 13+, SharedPreferences + attachBaseContext below it (no AppCompat). A Hebrew interface shows no English (2026-10-11): titles fall back to English only when no Hebrew title exists; descriptions and categories are hidden rather than shown in English; refs and segment numbers follow the interface language (they used to follow the text layout); server error details are replaced by a Hebrew message. An English interface keeps a Hebrew secondary line under titles. The server supplies `he_categories` and `author_names` (from `topics.bson`). Not yet: the text's default layout doesn't follow the interface language.
- **Search v2** (2026-10-14):
  - **Matcher:** `core/text/SearchMatch.kt` ports the server's `search.Expand`, `search.Match` and snippets. The forms table is `TsvForms` in tests and `FormsFile` on the phone, a memory-mapped file read by binary search with only its line offsets in memory. Checked against the shared `match.tsv` and `forms.tsv`.
  - **Index files:** `data/local/IndexFile.kt` reads a book's index (the same hash, Golomb–Rice and gamma coding as the Go writer; a test checks a hash against Go's).
  - **Storage:** `LibraryStore` keeps an index only while it matches the installed book file and the normaliser version. An updated book drops its old index and is scanned until the new one arrives. The forms table is stored inflated (`<sha256>.forms`) and goes with the last book.
  - **Downloads:** a book's download fetches its index after the book; the forms table is fetched once, like the dictionary. A background pass fetches the indexes that earlier downloads lack.
  - **Search:** `OfflineLibrary.search` takes the candidate blocks from the index (tier 1 looks up only the exact words) and verifies them. A `word*` or a book without an index reads every block. `SearchRepository` pages tier 1, then tier 2, across the scoped books in search order (cursor `o:<tier>:<book>:<slot>`).
  - **Results screen:** the scope chip and sheet, an "all forms" chip, a chip per form (tap to turn it off), and a label on hits that matched a form.
  - **Tests:** `LibraryTest` checks that the offline hits equal the server's `order=library` responses on the test corpus (forms, all forms, dropped forms, exact only, a two-book scope), and that every word of every block is found in its index.
  - **Measured** on a laptop JVM with the real files (`OfflineSearchBench`, run with `SEFARIA_LIBRARY` set): across the Bavli, Shulchan Arukh and Mishnah Berurah (43 books), the first page of 20 hits takes 5–41 ms warm and 109 ms at most cold. Reading every hit of a tier takes 0.1–0.8 s. Without index files, מוקצה took 1.08 s instead of 0.11 s.
  - **Not yet:** checked by hand on a device or emulator, and recent scopes.
- **Library files** (2026-10-13, replacing the Phase 5 packs): a download is the book's file from `/v1/library` (SERVER_SPEC §7a), plus, the first time, the shared dictionary and the links file. They live in `files/library/` as downloaded (`<sha256>.sfb`, `.dict`, `.sfl`) and are read with `java.util.zip.Inflater`, one block (about 64 KB of text) at a time, with the last 16 blocks kept decoded; no SQLite and no Room table: the installed list is the directory plus each file's header. `OfflineLibrary` answers with the server's rules: a downloaded book's sections in its default versions (with link counts), connections of any segment from the links file (with text when the linked book is downloaded too), and offline search by scanning the downloaded text with `SearchText` (Zohar's Hebrew, the largest book, scans in about 0.3 s on a laptop JVM). The links file serves a book only when the installed book file is the one its records were built for; otherwise the server answers. "Update available" means the server lists another file for the book. The first launch of this version deletes old packs (`files/packs`). Downloads still run in the app scope, resume with `Range`, and check size and sha256 (the file name). Not yet: a Wi-Fi-only setting, the "downloaded" badge, sharing between phones.

## 11. Testing
- **Unit:** the ref parser against the **shared server test vectors**, the HTML parser, gematria, niqqud stripping, and repositories (fake API + in-memory Room).
- **Integration:** MockWebServer contract tests that use JSON fixtures recorded from the real server (golden refs).
- **UI:** Compose tests for the reader (open at a ref, scroll up and down across sections, switch layout).
- **Performance:** Macrobenchmark for startup and reader scroll, run in CI on an emulator.
