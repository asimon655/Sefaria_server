# Android App Specification

_Describes the app as built (repo `../sefaria_app`, package `org.asimon.sefaria`), and marks what isn't built yet. Companion docs: [SERVER_SPEC.md](SERVER_SPEC.md), [ROADMAP.md](ROADMAP.md)._

## 1. Goals
- A **fast, native reader** for the Jewish library: any text within two taps or one search.
- **Offline-first:** what you've read stays available, and whole books, or the whole library, can be downloaded to read, follow connections and search with no network.
- **Hebrew-first and bilingual:** Hebrew, English, stacked or side by side, with correct RTL; a Hebrew interface shows no English.
- **Study tools:** connections, pinned commentators, bookmarks, history, a source trail, and daily learning.
- **Lean:** APK under 10 MB, cold start under 1 s on a mid-range phone, smooth scrolling.

**Not goals (v1):** accounts or sync, source sheets, social features, audio.

## 2. Stack

| Concern | Choice |
|---|---|
| Language / UI | Kotlin, Jetpack Compose, Material 3; minSdk 28, targetSdk 36 |
| DI | Hilt (with Hilt's WorkManager factory) |
| Navigation | Navigation Compose with type-safe `@Serializable` routes |
| Network | OkHttp 5, kotlinx.serialization; HTTP/2 (h2c to a plain-HTTP server in debug builds) |
| Storage | Room on the bundled SQLite driver; DataStore Preferences for settings; library files read with `java.util.zip.Inflater` |
| Background | WorkManager: downloads and daily maintenance |
| Tests | JUnit, kotlinx-coroutines-test, MockWebServer, Room on the JVM (bundled SQLite) |

One `:app` module:
```
org.asimon.sefaria
  core/ref        Ref model, parser and formatter, section navigation (mirrors the server's internal/ref)
  core/text       HTML subset → AnnotatedString, Hebrew utilities, search normaliser and matcher
  core/Trail.kt   the source trail
  core/Debug.kt   debug assertions (§8)
  data/remote     Api (typed results, ETag) and DTOs
  data/local      Room databases and DAOs (user data, library state, response cache), toc import, library files (BookFile, IndexFile, LibraryStore)
  data/repo       repositories: library, text, links, search, calendar, downloads, offline answers
  data/Settings   preferences (DataStore)
  feature/        home, library, book, reader, connections, search, saved, settings, downloads, onboarding
  ui/             theme, fonts, components
  work/           DownloadWorker, MaintenanceWorker
```

## 3. Navigation

Screens change with a 200 ms fade (a tab switch slides). Four destinations, **Home · Library · Search · Saved**: a bottom bar under 600 dp, a side rail from 600 dp (tablets, landscape), hidden in the reader. A setting hides the tab labels, which makes the bottom bar 56 dp instead of 80. Settings opens from Home's top bar. The search field lives only in the Search tab (and on the results page): a tap on the tab goes there, and a second tap, as in Google's apps, focuses the field and raises the keyboard (from the results page it first goes back to the field). Results and in-book searches count as the Search tab.

```
Home     ─► Today ─► Reader;  continue reading / recent ─► Reader
Search   ─► field ─► Reader (ref, place in a book) | Book | results ─► Reader
Library  ─► category ─► Book ─► Reader ─► connections (split / side pane) ─► Reader (+ trail step)
Saved    ─► Bookmarks | History ─► Reader
Settings ─► downloads (count, size, delete all), reading, interface, server
```

First launch shows a short onboarding screen: interface language and text layout.

## 4. Screens

### 4.1 Home
- **Continue reading** (the latest visit, with its trail), **Today's learning** (§4.6), and recently read books.
- Not yet: deep links (`sefaria-app://ref/…`, `https://<host>/r/…`).

### 4.2 Library
- The category tree from the `toc_node` table (§6.3); category rows show the en/he name and a short description, book rows the title and short description. A thin bar in the category's colour marks each row (one muted colour per top-level category, also on connection chips and trail chips; black in E-ink). Rows sit 12 dp from the screen edges.
- **Downloads from the list:** a book row has a download button showing queued, progress (tap to cancel), downloaded, update, or retry. A category row has "download all", which first asks (number of books and size) and then shows how many are done. The top bar offers the same for the whole level. Three downloads run at a time.
- Not yet: a "downloaded" badge on rows.

### 4.3 Book
- Header: titles, categories, description, authors, and the editions shown (each language's default version) with their licenses.
- Structure: a grid of sections for jagged books (chapters, simanim; a daf grid with amudim for Talmud, right to left in Hebrew), an expandable tree for complex books, and a tab for each alt structure (Parashot, Topics, Venice and Vilna pages…; scrolling tabs when there are several). An alt structure is a tree too: a row with a ref opens it, a row with children expands (with its own button when the row also opens), and a parasha expands to its seven aliyot with their verses. A row without a name shows its range.
- Actions: continue reading, download (with size), search in this book.
- Not yet: a version picker (the reader always shows default versions).

### 4.4 Reader
- **Continuous scroll** across sections, both ways. It opens at any ref with the segment in view and highlighted. The view model keeps a window of up to 9 neighbouring sections (`SectionWindow`: the far end goes once it is well off screen, and loads again on the way back) and loads `next`/`prev` from the book's schema (`core/ref/Navigation.kt`, contract-tested against the server), so paging works offline; `LazyColumn` keys keep the position when sections are prepended or dropped. The next section is fetched about a screen and a half before the reader reaches it. The segment at the top is kept in the saved state, so the reader comes back where it was read to after the system ended the process.
- Inline section headers (`פרק יז`, `Chapter 17`, `דף ב.`); segment numbers (gematria in Hebrew) with each segment's link count.
- **Layouts:** Hebrew, English, stacked, side by side. Alignment is free because slot `i` is the same ref in both languages. Text is always fetched in both languages, so switching needs no request.
- **Text flow:** a segment per line, or as a paragraph (single-language layouts; a tap selects the verse under the finger).
- **Display:** font size (slider and pinch), Hebrew and English fonts (any font installed on the device), niqqud and cantillation toggles, keep screen on, theme.
- **Themes:** System, Light, Stone, Sepia, E-ink, Dark, Black; each sets every colour role.
- **Selection:** long-press selects a segment, a tap extends the range; the selection bar has bookmark (a range is bookmarked as a range), copy and share, with one citation (`בראשית א:י-יד`).
- **Connections** (§4.7): tapping a segment opens them.
- **Snap to verse** while connections are open (on by default, per-line flow only): a scroll or a tap settles a verse 32 dp below the top, and the panel follows that verse. A verse taller than the screen scrolls freely until the next one passes the middle (`feature/reader/Snap.kt`).
- **Source trail:** opening a connection adds the selected segment to the new reader's trail, shown as chips under the top bar; a chip returns to that step. History keeps the trail, so Home and History resume a path with it.
- **The title** in the top bar (with a ▾) opens the book's page and its table of contents; back to that page when the reader was opened from it.
- The reading position is saved per book, and every visit goes to history.

### 4.5 Search
- **The field** (the Search tab, §3) is a filled pill. While typing, the list under it starts with "Search texts for …", which is always there and so never moves, then "Go to <ref>" when the query parses as a ref, matching books, and named places in books ("מנחה" → סידור אשכנז - שבת - מנחה, "בראשית ראשון" → the first aliyah of Bereshit; they open in the reader; a place shows its own name, with its book and what's above it on a second line). The letters typed are marked in each name. The list scrolls.
- **Two sources, so the list follows every letter.** The phone matches the books of the `toc_node` table by name itself (`CompletionRepository.local`, `TitleMatch`): the whole name, its start, the start of a later word, every word in any order, inside a word, then with typos (1 edit for words of 4–6 letters, 2 from 7; shorter words exact), on folded names (no niqqud, quote marks or final letters). The names are folded once and kept in memory while the stored tree is of the same build; a query then takes a few ms, with no request. That list shows at once; `/v1/complete` is asked after a 90 ms pause in typing and its fuller list (the ref, the places in books) replaces it. When the phone has nothing of its own for a query (a ref), what's shown stays until the server answers. The last 64 answers are kept, so a deleted letter or a repeated word doesn't ask again. Without the network the phone's list is all there is: no refs and no places in books. The keyboard's search key opens the query as a ref if it is one: by the server's completions for this exact text, or, when Enter came before them, by asking `/v1/resolve` (for at most 1.5 s); otherwise it runs a full-text search.
- **The scope can be chosen before searching.** Under the field the Search tab has the same scope chips as the results page (the chip that opens the picker, then a chip per choice), and "Search texts for …" says where ("in Tanakh and 2 more"). The choice goes to the results in the route (`SearchRoute.scope`, `Scope.encode`: a line per choice, compacted; "the downloaded books" is one word, read back as whatever is downloaded then) and is kept in the tab's saved state. It doesn't narrow the suggestions.
- **An empty field** shows things to tap, each filling the field: places to open (Genesis 1:1, Berakhot 2a, Mishneh Torah, Minchah, Bereshit Rishon) and words to search for.
- **Results** (`SearchRoute`): infinite scroll, Hebrew/English chips (defaulting to the query's script), and the **scope**: a chip that opens the picker, then a chip per chosen category or book (a tap removes it). The picker is a full-height sheet: the choices as removable chips, shortcuts for the whole library and the downloaded books (with their count), a filter, and the TOC tree. A category's row opens it and shows its number of books; its box covers all of them, shows "partly" when only some of what's under it is chosen, and ticking it replaces those choices (`ScopeTree`). The filter finds categories and books by either name (`TitleMatch`: niqqud and typos forgiven), each with its category path. The scope goes to the server as repeated `category=`/`book=`, in as few names as say it (`ScopeTree.compact`: a category whose every book is chosen stands for them, and all of them is the whole library), so "the downloaded books" of a whole library is no names, not six thousand; on the results page it is one chip.
- **Forms:** Hebrew words also match their prefix forms (בשבת, השבת for שבת). The forms used show as chips, each of which can be turned off (`drop=`); an "all forms" chip adds the word's other forms (`forms=all`). Hits that matched a form are labelled.
- **Online**, results are ranked by the server (SERVER_SPEC §6.6).
- **Offline** (when the server can't give the first page just now: no network, `search_busy`, a timeout, a 5xx), `SearchRepository` searches the downloaded books, several at a time on every core, in two tiers, exact then forms, each in library order (texts, then commentaries and targumim, each in TOC order: `InstalledDao.searchBooks`, from the TOC's `dependent` flags). For each book in scope it first checks the book's word filter, if the filter file is downloaded (§6.5): a book that lacks a word (in every allowed form) is skipped. Then it looks the words up in the book's index file, inflates only the candidate blocks and verifies them with the ported matcher (`core/text/SearchMatch.kt`), so for the books on the phone the hits equal the server's `order=library` hits, in the same order. A book without an index reads every block. `word*` is online only: it has no index path, so offline it would read every block of every book; offline the page says that prefix search needs the internet. A line says that only downloaded books were searched. The offline cursor is `o:<tier>:<book>:<slot>`.
- **Cost:** a few binary searches in the forms table, each book's index (a few KB), and the candidate blocks (about 1 ms each). While the results page is open, a `SearchSession` keeps the downloaded books in search order (one query), their category paths, the book and index files it opened, its last 32 blocks and 64 decoded books; it goes when the page closes, and an install or delete makes it stale. Search never fills the reader's caches. Across 43 big books (Bavli, Shulchan Arukh, Mishnah Berurah) the first page of 20 hits takes 5–41 ms warm, 109 ms at most cold, on a laptop JVM. With all 6,504 books downloaded (`WholeLibrarySearchBench`), a first page takes 160–350 ms cold and 19–254 ms warm, a query with no hits 490 ms cold and 33 ms warm; the session holds about 12 MB. The filter file cuts the no-hit query to 141 ms cold and 8 ms warm (321 and 20 ms without it, in the same run) and the session to about 8 MB; queries with hits fill their first page from the first books either way.
- Not yet: offline ref jump, recent searches and scopes.

### 4.6 Today
- "Today's learning" on Home: one row per schedule (title, display name, special-Shabbat note). A tap opens the item's first ref, highlighted.
- Settings: Israel or diaspora (default Israel when the device's region is IL) and the haftarah custom (Ashkenazi or Sephardi).
- `CalendarRepository` sends the device's local date and caches each day as a response; Home also fetches the next six days, so Today works offline for a week. Home reloads when the date or the settings change.
- Planned: the whole calendar in Room, downloaded once per build (§6.4), so Today works offline indefinitely and a home-screen widget can read it.

### 4.7 Connections
- On phones a **split** below the text (drag the handle to resize); from 600 dp a **side pane**. While open, the panel follows the reading: when a scroll ends, the first segment at the top becomes the selected one. Back closes it.
- The panel starts with a thin strip (the ref, the resize grabber, close). Then **category chips** with counts (a filter, kept from verse to verse); **pinned commentators** (a star on a book; pins are by collective title, so "Rashi" stays pinned from Genesis to Exodus), whose text shows directly for each verse; then every book with its count.
- Tapping a book opens it full-panel, where swiping moves to the next or previous book in the list's order (pinned first, within the chip filter). Tapping a linked text opens it in the reader, with a trail step.
- Texts come per book (`/v1/links/{ref}?with_text=1&book=…`) and are cached; offline they come from the links file and the downloaded books (§6.2).

### 4.8 Saved
Two tabs: **Bookmarks** (ref, preview; a button removes one, with a moment to undo) and **History** (by day, with trails; clearing it asks first). Not yet: notes.

### 4.9 Settings
Interface language (Device, English, עברית), text layout and flow, fonts and size, niqqud, cantillation, theme, keep screen on, snap to verse, tab labels, Israel/diaspora, haftarah custom, downloaded books (count, size, delete all), server URL, About (build id). Not yet: Wi-Fi-only downloads, a cache size limit.

**Interface language:** English and Hebrew string resources. The app follows the device language; Android 13+ also has a per-app language in system settings (`localeConfig`), and the in-app picker uses LocaleManager there and SharedPreferences with `attachBaseContext` below it. A Hebrew interface shows no English: titles fall back to English only when no Hebrew title exists, English-only descriptions and categories are hidden, refs and segment numbers follow the interface language, and server error details become a Hebrew message. An English interface keeps a Hebrew second line under titles.

## 5. Text rendering
- `core/text/Html.kt` parses the HTML subset (SERVER_SPEC §6.3.1) into `AnnotatedString` in the repository layer on `Dispatchers.Default`; composables never parse.
- `big` → 1.2 em, `small` → 0.8 em, `b`/`strong` → bold, `i`/`em` → italic, `br` → line break, `span.mam-spi-pe`/`mam-spi-samekh` (parasha breaks) → a marker. Footnotes are dropped (the build removes them; the parser also drops any `<sup>` or `<i>` whose attributes mention "footnote", for older cached texts).
- Niqqud and cantillation are stripped during the parse by Unicode range.
- Direction is set per text block (`TextDirection.Rtl`/`Ltr`); the app's layout direction follows the locale.

## 6. Data

### 6.1 Principles
- Remote data comes through repositories that return `Load` results (`Ok(value, offline)` or `Err`); user data (bookmarks, history, positions) are Room flows.
- The API client returns typed results (`ApiResult`: `Ok`, `NotModified`, `Failure` with `Http`, `Network` or `BadResponse`) and never throws for HTTP or network failures. A cancelled coroutine cancels its call on the wire (`Call.await`): a search typed past, or the connections of a verse scrolled past, stops instead of running on and counting against the rate limit. A busy server's `Retry-After` of up to 2 s is waited out once.
- **One error policy** (`AppError`, `data/Load.kt`): the server's error codes become `NotFound`, `Rejected` (400), `Busy` (429, `search_busy`), `SearchTimeout` (`search_failed`), `Server`, and the phone's own `Storage` (no room). `AppError.transient` says whether waiting may cure it (no network, busy, timeout, 5xx): then the cache serves its copy, search turns to the downloaded books, and a download stays queued for the worker to retry. Everything else fails the same way however often it is tried, and is shown.
- The build id is the ETag. The app learns the server's build from `/v1/manifest` at start, again whenever it comes back to the screen after 10 minutes, and from any response that carries a later build; data from an older build is revalidated lazily with `If-None-Match`, so an unchanged response costs a `304`. A cached response this app can't decode is dropped and fetched again.
- Read order for texts and connections: downloaded library files, then the response cache, then the network.

### 6.2 Storage
| Where | What |
|---|---|
| `databases/user.db` (`UserDb`) | The user's own data: `bookmark`, `history` (with its trail; the daily tidy keeps the latest 2,000 visits), `reading_position`. One file with no write-ahead log beside it, so a backup of it is whole |
| `databases/sefaria.db` (`SefariaDb`) | The library's state: `listed_file` (the server's `/v1/library` listing, with the download queue in `queued`), `installed_file` (downloaded files), `toc_node` (the category tree; screens read it a level at a time), `synced` (which listing and which build's tree are stored). Versions 2 and 3 migrate (`MigrationTest`): a fresh start would make the next tidy delete every download |
| `cacheDir/responses.db` (`CacheDb`) | The response cache: one `cache` table (key, json, etag, fetched_at, last_access) holding book, text, links and calendar responses verbatim, keyed by request (`text:Genesis.1\|he=d,en=d`). In the cache folder, so "Clear cache" and the system can empty it; never migrated; a failed read or write falls through to the network |
| `files/library/` | Downloaded library files as served: `<sha256>.sfb`, `.sfi`, `.dict`, `.sfl`, `.sfw`, and the forms table inflated to `<sha256>.forms` |
| DataStore `settings` | Preferences |

The databases use destructive fallback while the app is unreleased: a schema version without a migration starts empty.

**Library files** (SERVER_SPEC §7) are read in place: `BookFile` inflates one block (about 64 KB of text) at a time; `LibraryStore` keeps the reader's last 32 book headers and 16 blocks, and reads take no lock while they read or inflate (installs and deletes go one at a time); `IndexFile` reads a book's index (the same hash and Golomb–Rice/gamma coding as the Go writer); `FormsFile` memory-maps the forms table and binary-searches it with only its line offsets in memory (4 ms to open, 1.5 µs a lookup on a laptop JVM); `FiltersFile` memory-maps the word filter file and keeps only its table of book files in memory (a check reads 3 bytes, as `fuse.Filter.Contains`). `LibraryStore` checks size and sha256 (the name) on install, keeps an index only while it matches its book file and the normaliser version, uses a book's word filter only while it names the installed book file, and removes the forms table with the last book; the optional links and filter files stay until deleted in Settings. `OfflineLibrary` answers as the server would: sections of downloaded books in default versions with link counts, connections of any segment from the links file (with text when the linked book is downloaded too; only when the installed book file is the one the records were built for), and search (§4.5). `LibraryTest` checks these answers against the server's responses on the test corpus.

### 6.3 The category tree
The tree lives in the `toc_node` table, so it's there offline and after the cache is cleared. When the server's build differs from the one in `synced`, `LibraryRepository.toc()` downloads `/v1/toc.sqlite` (SERVER_SPEC §6.3.3) into `cacheDir/toc/` with the stored build as `If-None-Match`, and `importToc` (`data/local/TocImport.kt`):
1. attaches the file to Room's writer connection (`ATTACH` can't run inside a transaction);
2. checks `user_version` and reads the file's build id;
3. in one transaction, replaces `toc_node` with `INSERT … SELECT` over named columns and stamps `synced`;
4. detaches it; the downloaded file is deleted.

A failure leaves the old tree in place; a `304` restamps the old tree with the new build. Copying 7,752 nodes takes about 5 ms on a laptop JVM. `TocRepositoryTest` builds the file from the server's `toc_schema.sql` (a fixture symlink) and checks that the server's columns equal Room's.

### 6.4 What else to keep in Room (decided 2026-10-22)
Measured on build 2025-09-21:
- **Calendar: yes.** A table of about 3 years (a year back, two ahead) is 2.8 MB in Room and 294 KB to download as gzipped JSON (490 KB as SQLite). It replaces a request per day and makes Today work offline indefinitely. The server's day logic (one entry per schedule: exact date, the coming Shabbat, or the week since Sunday; Israel or diaspora) is one query.
- **Book titles: yes, with offline ref parsing.** A title table (every book's names) makes completion and ref jump work offline. About 2 MB in Room, 160 KB as gzipped JSON.
- **Library listing:** already in Room. As SQLite it would be 61% bigger to download (mostly sha256 names), so it stays JSON.
- **Forms table: no.** The memory-mapped file is as fast as a table and smaller on disk and to download.

### 6.5 Downloads
- A book download fetches its book file, then its index file; the first download also fetches the dictionary and the forms table (1.0 MB together). A background pass fetches index files that earlier downloads lack. Index files and word filters made for another normaliser than the app's (the listing's `norm`) are not listed, so not downloaded.
- **Optional downloads** (`SharedFiles.optional`): the links file (19.8 MB, "Offline connections") and the word filter file (51.8 MB, "Faster offline search") download only when asked. The whole library's "Download all" dialog offers each one not downloaded as a button with its title and size, showing its progress once tapped. The other download dialogs (a category's, a book's page) only say which aren't downloaded and that Settings has them. Settings › Downloads lists both, with download, progress and delete, and "Delete all downloads" removes them too. Once downloaded, the library sync keeps them current. Online, connections come from the server either way.
- Downloads run in `DownloadRepository` (its StateFlows drive the UI), eight at a time (two being verified), resume with `Range`, and check size and sha256: a file downloaded in one go is hashed as it arrives, a resumed one is read once to verify. Each is synced to disk before it is installed. On a checksum mismatch the listing is fetched again once.
- **Room on the phone:** a download that can't fit isn't started (`AppError.Storage`, told apart from a network failure), and the "download all" dialog says so and disables its button. Failures that waiting may cure (no network, a busy or failing server) stay queued; the others show on the book, and Settings › Downloads has "Retry failed downloads".
- `DownloadWorker` (unique, KEEP) starts whenever a download is queued: a foreground `dataSync` worker with a progress notification ("3 of 12 books") and a Pause button, which pauses every download. It resumes the saved queue (`listed_file.queued`, kept across new listings) after the process ended, waits for the queue, and retries while network failures are pending (linear 30 s backoff). Android 12+ may refuse a foreground service from the background; then it runs as plain work. The notification permission (Android 13+) is asked once, at the first download.
- "Update available" means the listing names another file for the book. The stored listing is the server's when its checksum is the one `/v1/manifest` gives (`library`); a listing remade on the same build is fetched again.

### 6.6 Maintenance and startup
- `MaintenanceWorker`, daily while the phone is idle and the battery isn't low: trims the response cache to 200 MB (least recently used first), tidies the library folder and prunes the history.
- An exception nothing caught in the app scope (a download, a library sync) is logged and the rest carries on; a debug build still stops on it.
- The first frame waits (at most 0.5 s) for the stored settings, so the user's theme, text size and layout are drawn at once and not after a flash of the defaults; the window before it follows the system's light or dark mode.
- Nothing waits on the main thread: `App` injects its singletons lazily and builds them off the main thread; only the build id is fetched at once. WorkManager is scheduled once the first frame is drawn and the main thread is idle, and a download worker in a process started for a screen waits 2 s more (`Startup.settled`).

## 7. Networking and privacy
- `BuildConfig.API_BASE_URL`: debug builds use `http://10.0.2.2:8080` (the host, from the emulator; `-Psefaria.apiBaseUrl=…` changes it, for example `http://localhost:8080` with `adb reverse`) and speak h2c (`-Psefaria.h2c=false` for an HTTP/1.1-only server). Release builds use HTTPS: `-Psefaria.apiBaseUrl`, or `https://sefaria.invalid` until there is a server (the release workflow passes the repository variable `SEFARIA_API_BASE_URL`). The server URL can also be changed in Settings. Cleartext is allowed in debug only.
- OkHttp: timeouts of 10 s to connect and 20 s to read; gzip is transparent; up to 24 calls at a time to the server (downloads and the reader's requests together).
- Everything is on the device; there's no analytics. **Backup:** cloud backup and device-to-device transfer carry the preferences, DataStore and `user.db` (bookmarks, history, positions): `data_extraction_rules.xml`. Not `sefaria.db`, which says what this phone has downloaded, nor the downloads.

## 8. Testing
- **Unit (JVM, `./gradlew :app:testDebugUnitTest`):** the ref parser on the server's `vectors.tsv` and `fixture_catalog.json`; the HTML parser; Hebrew utilities; the search normaliser, forms and matcher on the server's `normalize.tsv`, `forms.tsv` and `match.tsv`; the reader's rows and snapping; the trail; the API with MockWebServer (including HTTP/2); the response cache; the toc import; downloads (queue, resume, checksums); and contract tests on JSON recorded from the server (prev/next computed in Kotlin against the server's).
- **Library parity:** `LibraryTest` runs on the fixture the server's `TestLibrary` writes: offline text, link counts, connections and search equal the server's responses.
- **Opt-in (environment variables):** `OfflineSearchBench` and `DownloadBench` on the real library files (`SEFARIA_LIBRARY`), and `SearchAssessment`, which compares the app's offline search with a running server over many queries (`SEFARIA_SERVER`).
- **Device (`connectedDebugAndroidTest`):** `DatabaseTest`: the bundled SQLite has FTS5, and the cache trim drops the least recently used entries.
- **Debug assertions** (`core/Debug.kt`): `debugAssert(condition) { message }` states what the code assumes about its state and data (a book's slot layout, one line per slot in a block, link records in order, the reader's sections being neighbours, a write holding the library's lock). A failed one throws in debug builds and in the JVM tests; a release build has none (`BuildConfig.DEBUG` is constant there). They are not error handling: what the server or a damaged file can really do gets an `AppError`.
- Not yet: Compose UI tests, Macrobenchmark and baseline profiles.

### 8.1 Release builds
- **Reproducible:** a release APK is a function of the commit. Inputs are pinned: the Gradle distribution by checksum (`gradle-wrapper.properties`), every plugin and library by SHA-256 (`gradle/verification-metadata.xml`; a mismatch fails the build), the build's JDK (`gradle/gradle-daemon-jvm.properties`), exact versions in `libs.versions.toml`. The APK holds nothing of the machine: no `vcsInfo`, no `dependenciesInfo`. Builds are from a fresh clone, since an incrementally built tree can give other bytes.
- **`scripts/reproduce.sh -r <tag> [apk]`** builds a tag or commit in a temporary clone, prints its SHA-256 and compares with an APK. Three runs on macOS gave the same hash; Linux against macOS is not yet compared.
- **CI (`.github/workflows/release.yml`):** on a `v*` tag, a published release or a manual run. It checks that the tag is `v<versionName>`, runs the unit tests, builds twice in separate directories and fails if the bytes differ, then attaches `sefaria-<version>-unsigned.apk`, `SHA256SUMS` and `BUILD_INPUTS`. With the signing secrets (`SIGNING_KEYSTORE_BASE64`, `SIGNING_KEYSTORE_PASSWORD`, `SIGNING_KEY_ALIAS`, `SIGNING_KEY_PASSWORD`) it attaches a signed `sefaria-<version>.apk` too. Not yet run on GitHub.
- **Changing a dependency:** regenerate the checksums (`--write-verification-metadata sha256`, README) and review that diff. Gradle hashes only the current platform's `aapt2`; the Linux and Windows jars are added by hand.

## 9. Targets
| Metric | Target | Status |
|---|---|---|
| Cold start to Home | < 1 s, mid-range phone | Not measured on a real phone |
| Open a cached chapter | < 100 ms to the first segment | Not measured |
| Open an uncached chapter on 4G | < 400 ms p50 | Not measured |
| Reader scroll | < 1% janky frames | Not measured (the emulator's software GL makes timings meaningless) |
| APK size | < 10 MB | Release 8.3 MB universal (Oct 11) |
| Crash-free sessions | > 99.5% | After release |

**Accessibility:** TalkBack reads a verse as its ref (in place of its bare number), its number of connections and its text, with "show connections" and "select" as the tap and long-press actions; dynamic font size, contrast at least 4.5:1, touch targets at least 48 dp. Not yet checked on a device.
