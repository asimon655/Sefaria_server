# Roadmap

_As of 2026-10-22. Companion docs: [SERVER_SPEC.md](SERVER_SPEC.md), [APP_SPEC.md](APP_SPEC.md)._

Principles: **KISS** (the simplest design that meets the target; SERVER_SPEC §1). **Vertical slices** (data → API → app), so each feature works end to end early. **Every phase ends with a measurable check.**

## 1. Where things stand

The server and the app work end to end on the full library (6,504 books): reading, connections, search with Hebrew forms, daily learning, and downloads that read, link and search offline. Nothing is deployed or released yet.

| Phase | Done | Result |
|---|---|---|
| 0. Foundations | 2026-10-09 | New Go layout, shared ref test vectors, a dev subset build. The prototypes (`kv/`, `data_map/`, the Python builders, the old app) were replaced. FTS5 works with the bundled SQLite driver on Android. |
| 1. Ref model and builder | 2026-10-09 | Go ref parser and formatter (URL, human and Hebrew forms, Talmud, ranges, alt titles, gematria). The builder's corpus step: 6,504 books, 10,636 versions, union slot layout, explicit default versions, 0 check failures. |
| 2. Read API | 2026-10-09 | `/v1/manifest`, `toc`, `books`, `text`, `resolve`; ETags, gzip, errors. 92–105 k req/s for a chapter, p99 ≤ 2 ms. |
| 3. App reader | 2026-10-11 | Library, book page, continuous reader (four layouts, niqqud and cantillation, themes), bookmarks, history, settings, Hebrew and English interface. Checked on an API 36 emulator, offline included. |
| 4. Connections | 2026-10-11 | 3.78 M links, 99.1% resolved; `/v1/links` grouped by category; link counts in every text response; the split or side-pane connections panel with pinned commentators and a source trail. Matches sefaria.org on Genesis 1:1. |
| 5. Offline | 2026-10-13 | Library files (SERVER_SPEC §7): one zlib file per book, 753 MB for the library, named by checksum so an update downloads only changed books, plus one links file. The app reads, links and searches downloaded books offline, with answers equal to the server's (`LibraryTest`). They replaced per-book SQLite packs (5.1 GB). |
| 6. Search | 2026-10-14 | FTS5 index, ranked search with Hebrew prefix forms and "all forms" from Sefaria's lexicon (83% of Hebrew tokens covered), any scope, completion. Offline search over per-book index files, equal to the server's library order. The query test set passes (59/59). |
| 7. Today | 2026-10-12 | `/v1/calendar` (12 schedules, Israel and diaspora, haftarah customs); "Today's learning" on Home, a week cached ahead. |
| — | 2026-10-22 | The category tree comes as SQLite (`/v1/toc.sqlite`) and is copied into Room in one statement. |

## 2. Next

### 2.1 Search fixes (from the assessment of 2026-10-18)
The assessment compared online and offline search on 91 queries over 121 real books (offline hits equal the server's in every case) and on the whole library. Two of its bugs are fixed since: books whose `alt_structs` hold a null no longer break decoding, and offline search reads the book order from Room instead of loading every book's metadata on every page. Still open, checked again on 2026-10-22:
- [x] **Enter before completions arrive skipped the ref jump** (2026-11-10): Enter now asks `/v1/resolve` when the completions haven't come.
- [x] **Short prefixes timed out** (2026-11-10): a prefix is at least 3 letters (a shorter `word*` matches exactly), a search reads one cursor instead of asking the index again per batch (`שבת*`: 254 ms to 78 ms), and the app turns to the downloaded books on a timeout or a busy server.
- [ ] **Offline search with a big library, on a phone.** With all 6,504 books downloaded (laptop JVM, `WholeLibrarySearchBench`), a first page takes 0.1–0.2 s cold, and a query with no hits 321 ms cold and 20 ms warm, or 141 and 8 ms with the optional word filter file (SERVER_SPEC §7.3), which skips books that lack a word. `word*` is online only. Still to do: measure on a phone with the whole library, which will be several times slower; if pages are slow there, a time budget per page that returns what it has with a "continue searching" row.
- [ ] **No ref jump or completion offline.** Pressing Enter on `בראשית א` offline searches the text. Keep the books' titles in Room (APP_SPEC §6.4) and parse refs with the app's parser.
- [ ] **Completion misses common ways of typing a ref:**

  | Typed | Expected |
  |---|---|
  | `ברכות דף ב`, `בראשית פרק א` | Berakhot 2a, Genesis 1 (the words "דף", "פרק") |
  | `Gn 1` | Genesis 1 |
  | `רש"י בראשית א א`, `Rashi Genesis 1:1` | Rashi on Genesis 1:1 (no "on") |
  | `Mishneh Torah Sabbath 1`, `Rambam Shabbat 1` | Mishneh Torah, Sabbath 1 |
  | `פרשת נח`, `Noach` | the parasha (an alt structure); `נח` lists Nahum first |
  | `x` | nothing (it lists "B'Mareh HaBazak Volume X") |
- [ ] **Query quality:** abbreviations collide with words (`ר"ע` searches `רע` and finds "evil"; also `ק"ש`, `ע"ז`, `ר"ה`), and `רבי עקיבא`, `ר' עקיבא`, `ר"ע` share no top hits; `ה'` doesn't match `יהוה` (`ה' אחד` misses Deuteronomy 6:4); spelling variants (`שיעור`/`שעור`; English `Shabbat`/`Sabbath`/`Shabat`, `Chanukah`/`Hanukkah`, `Akiva`/`Akiba`); introductions and bibliographies rank high (a lower prior); bold in snippets includes punctuation.
- [ ] Check the query test set by hand and grow it past 60 Hebrew queries.
- [ ] Optional: a light ranking offline (idf from block counts, the server's kind weights), so online and offline show similar first screens.
- [ ] The 2-core p95 (200 ms against 150 ms; SERVER_SPEC §6.6.5): measure again, now that rankings are cached for later pages and searches take turns.

### 2.2 Data in Room (decided 2026-10-22, APP_SPEC §6.4)
- [ ] **Calendar:** the build writes about 3 years of schedules; the app keeps them in Room and answers a day with one query. Today then works offline indefinitely, with no request per day.
- [ ] **Book titles** for offline ref parsing and completion (with 2.1).

### 2.3 App features not built yet
- [ ] Version picker (the reader shows default versions only).
- [ ] Notes per segment.
- [ ] Deep links (`sefaria-app://ref/…`, `https://<host>/r/…`).
- [ ] "Downloaded" badge in the library; Wi-Fi-only downloads.
- [ ] Recent searches and scopes.
- [x] Back up user data (2026-11-10): bookmarks, history and positions are in `user.db`, which cloud backup and device transfer carry (APP_SPEC §7).
- [ ] A Hebrew interface's default text layout follows the interface language.
- [ ] Optional: a home-screen widget for Daf Yomi or the parasha.

### 2.4 Release
- [ ] Measure on a real mid-range phone: cold start, opening a chapter, scroll jank (Macrobenchmark), offline search; add a baseline profile.
- [ ] Accessibility pass on a device (TalkBack: the reader's rows were reworked on 2026-11-10 but not heard; contrast, touch targets) and Compose UI tests for the reader.
- [ ] Before a beta: migrations for `user.db` instead of the destructive fallback (bookmarks must survive an update), and a way for an old app to learn that the server's formats moved on.
- [x] Server cold start back under 1 s (2026-11-10: 1.0 s, loading the parts of a build side by side).
- [ ] Decide the library codec before release (zlib now; SERVER_SPEC §7.4), since changing it later makes every user download their library again. Add a signed manifest.
- [ ] Deploy: a VPS behind Caddy with TLS, optionally a CDN for library files.
- [ ] Licensing: per-version attribution in the reader, an About screen, a decision on CC-BY-NC versions, and an app name that isn't "Sefaria".
- [x] Reproducible release builds and a release workflow (2026-11-11, APP_SPEC §8.1): pinned and checksummed inputs, `scripts/reproduce.sh`, GitHub builds a tag twice and attaches the APK and its SHA-256.
- [ ] First release run on GitHub: confirm a Linux build matches a macOS build byte for byte; add the signing secrets and `SEFARIA_API_BASE_URL`.
- [ ] Fix the 3 lint errors (`DownloadWorker.kt:79`, `AppNav.kt:232`, `Downloads.kt:245`); they don't block the build.
- [ ] Play Store: a privacy policy (no data collected), a closed test track.

**Exit:** a closed beta with real users and a crash-free rate above 99.5%.

## 3. Later
- Accounts and sync of bookmarks and notes (the first stateful server part; a separate service).
- Dictionary popups (`lexicon_entry` and `word_form` are in the dump).
- Topics, source sheets, audio.
- Search: spelling variants from aligned versions, abbreviation expansion from the corpus, versions other than the defaults, a context-aware analyser (Dicta's BEREL-seg) for the 17% of Hebrew tokens the lexicon misses.
- Sharing downloaded books between phones.
- iOS (if the ref, text and library code moves to Kotlin Multiplatform; it would need libz for the library's preset dictionary).

## 4. Risks
| Risk | Mitigation |
|---|---|
| Ref edge cases (complex books, default nodes, odd link refs) | Shared test vectors; the report counts failures instead of crashing; golden refs in the check step |
| Server and app drift apart | Shared vector and schema files, JSON fixtures recorded from the server, and `LibraryTest` on the server-written library fixture |
| A bad default version | The report lists every choice; users will be able to switch once the version picker exists |
| License terms (NC) | License metadata on every version; `-exclude-license` in the builder |
| Data on a USB drive, little disk on the laptop | A dev subset build; the builder streams; output can go to the drive |
| Scope creep toward sefaria.org parity | Non-goals in both specs; everything else waits in "Later" |
