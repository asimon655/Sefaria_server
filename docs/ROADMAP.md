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
- [ ] **Enter before completions arrive skips the ref jump.** Typing `Ber 2a` fast and pressing Enter runs a full-text search for it (`SearchBox`: the ref opens only if completions for this exact text have arrived). Resolve the ref on Enter instead.
- [ ] **Short prefixes time out.** `שב*` and `של*` give `503 search_failed` after 2 s on every try (`order=library` answers in about 1 s). The app shows an error and doesn't fall back to offline, which it does only on network errors and only for the first page.
- [ ] **Offline search slows with a big library.** With all 6,470 books downloaded (laptop JVM, warm): a typical first page takes 0.5–0.6 s, a word with no hits 4.9 s, `תפי*` 4.0 s, and `"אם אין אני לי מי לי"` 5.6 s. Each query opens every book's index; `word*` has no index path; common phrases pick almost every block. Options: a library-wide filter of which books hold each word hash, and a time budget per page that returns what it has with a "continue searching" row. The server now builds the word filter file (SERVER_SPEC §7.3). It cuts a no-hit word from 6,504 index lookups to about 16, but doesn't help common phrases or `word*`. Still to do in the app: an optional download and the check before opening an index. A phone will be several times slower than the laptop.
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
- [ ] The 2-core p95 (200 ms against 150 ms; SERVER_SPEC §6.6.5).

### 2.2 Data in Room (decided 2026-10-22, APP_SPEC §6.4)
- [ ] **Calendar:** the build writes about 3 years of schedules; the app keeps them in Room and answers a day with one query. Today then works offline indefinitely, with no request per day.
- [ ] **Book titles** for offline ref parsing and completion (with 2.1).

### 2.3 App features not built yet
- [ ] Version picker (the reader shows default versions only).
- [ ] Notes per segment.
- [ ] Deep links (`sefaria-app://ref/…`, `https://<host>/r/…`).
- [ ] "Downloaded" badge in the library; Wi-Fi-only downloads.
- [ ] Recent searches and scopes.
- [ ] Back up user data: include `sefaria.db` in cloud backup (APP_SPEC §7).
- [ ] A Hebrew interface's default text layout follows the interface language.
- [ ] Optional: a home-screen widget for Daf Yomi or the parasha.

### 2.4 Release
- [ ] Measure on a real mid-range phone: cold start, opening a chapter, scroll jank (Macrobenchmark), offline search; add a baseline profile.
- [ ] Accessibility pass (TalkBack labels, contrast, touch targets) and Compose UI tests for the reader.
- [ ] Server cold start back under 1 s (1.3 s with search, forms and the SQLite tree).
- [ ] Decide the library codec before release (zlib now; SERVER_SPEC §7.4), since changing it later makes every user download their library again. Add a signed manifest.
- [ ] Deploy: a VPS behind Caddy with TLS, optionally a CDN for library files.
- [ ] Licensing: per-version attribution in the reader, an About screen, a decision on CC-BY-NC versions, and an app name that isn't "Sefaria".
- [ ] Play Store: signing, a privacy policy (no data collected), a closed test track.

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
