# Roadmap

_Companion docs: [ASSESSMENT.md](ASSESSMENT.md), [SERVER_SPEC.md](SERVER_SPEC.md), [APP_SPEC.md](APP_SPEC.md)._

Principles: **KISS** (the simplest thing that meets the target, see SERVER_SPEC §0). **Build vertical slices** (data → API → app) so something works end-to-end early. **The ref model comes first**, because everything depends on it. **Every phase ends with a measurable exit check.**

Sizes: S = a few evenings, M = 1–2 weeks part-time, L = 3+ weeks part-time.

```
P0 Foundations ─► P1 Builder v1 ─► P2 Server v1 ─► P3 App MVP reader ─► P4 Connections
                                                         │
                                                         ├─► P5 Offline packs
                                                         ├─► P6 Search
                                                         └─► P7 Today + polish + release
```

---

## Phase 0: Foundations and cleanup (S)
**Server repo**
- [ ] Commit or stash the pending changes. Create a `prototypes` branch that keeps `kv/`, `data_index/`, `data_map/` and the Python scripts.
- [x] New layout: `cmd/sefaria-build`, `cmd/sefaria-server`, `cmd/sefaria-check`, `internal/{ref,corpus,api}`. Fix `go.mod` (direct dependencies), and pass the data path as a flag.
- [x] Write `internal/ref/testdata/vectors.tsv`: about 100 hand-checked refs covering Tanakh, Bavli (daf/amud, cross-daf ranges), Mishnah, Shulchan Arukh (titles with commas), a commentary with a default node, a complex book with an Introduction, and Hebrew inputs.
- [x] Make a small dev dataset (Torah, Berakhot, Shulchan Arukh OC, Rashi on Genesis) so the dev loop doesn't need the 9 GB dump or the USB drive.

**App repo**
- [x] The build-breaking and crashing fixes in APP_SPEC §10, items 1, 2, 4 and 5. (Done by the Phase 3 rewrite; the old code is on the app's `prototype` branch.)
- [x] Spike: Room + bundled SQLite driver, and check that FTS5 is available. FTS5 works (`DatabaseTest.bundledSqliteHasFts5`, passed on the API 36 emulator), so packs and offline search use FTS5.

**Exit:** both projects build. `go test ./...` runs, even if the vector tests are still failing.

## Phase 1: Ref model and builder v1 (L) ⭐ critical path
- [x] `internal/ref`: the parser and formatter for URL, human and Hebrew forms, address types (Integer family + Talmud), ranges, alt titles and gematria. Add fuzz tests.
- [x] Builder pass 1: index, categories and terms → node trees, title table and TOC.
- [x] Builder pass 2: shapes from `texts.bson` (schema-guided traversal), union slot layout, and **version selection** (fixes the 6-versions-of-Genesis bug).
- [x] Builder pass 3: `text.txt` (one segment per line) plus `offsets.bin`, for **Hebrew and English**, with license metadata.
- [x] `sefaria-check`: the validation report and the golden refs.

**Status (2026-10-09): done.** The full build takes 173 s and peaks at 452 MB RSS: 6,504 books, 10,636 he/en versions, `text.txt` 3.3 GB. `sefaria-check` reports 0 failures. Not done: Hebrew prefix forms beyond the basics and fuzz tests; the TOC order is heuristic.

**Exit:** a full build from the dump in under 30 minutes. 0 unknown address types, 0 refs containing `default`, and the golden refs pass. The report lists the chosen default version for every book.

## Phase 2: Server v1 read API (M)
- [x] `internal/corpus`: an mmap reader and title map. Restart to switch builds.
- [x] Endpoints: `manifest`, `toc`, `books/{title}`, `text/{ref}` (ranges, section grouping, prev/next, version params), and `resolve`.
- [x] Errors, ETag/304, compression and `/healthz`. (`/metrics` is deferred under KISS; access logs only.)
- [x] Benchmarks against SERVER_SPEC §6.4, and a comparison with the old `data_map` (RSS, startup time, req/s).
- [ ] Deploy to a VPS behind Caddy with TLS.

**Status (2026-10-09): done except deploy.** Measured on the full corpus (M-series laptop, `ab -k -c 32`):
- Startup takes 570 ms.
- A chapter or daf serves at 92–105k req/s plain and 38k req/s gzipped, with p99 ≤ 2 ms.
- The Go heap is 133 MB (1.04 M `Shape` objects). RSS is 349 MB, which includes mmapped text pages. If RSS matters, the next step is storing leaf section counts as `[]int32` instead of one `Shape` per chapter.

**Exit:** p99 under 5 ms for a chapter, RSS under 200 MB, cold start under 1 s. Contract fixtures are recorded for the app (done: `app/src/test/resources/fixtures`, recorded from the dev corpus).

## Phase 3: App MVP reader (L)
- [ ] Data layer: the Room schema (APP_SPEC §6.2), the API client with typed errors and the ETag cache, and the repositories.
- [ ] Library (TOC tree), Book TOC (chapter or daf grid, complex tree), and the Reader with bidirectional paging, open-at-ref, Hebrew/English/bilingual layouts, and font size.
- [ ] HTML-subset parser off the main thread. Niqqud and cantillation toggles.
- [ ] Reading position, history and bookmarks (Room). The Saved tab.
- [ ] Settings (DataStore). Configurable server URL.
- [x] Kotlin ref parser that passes the shared vectors.

**Status (2026-10-11): built and checked on an API 36 emulator against the full corpus.** Branch `p3-reader` in the app repo.
- [x] Data layer: `Api` (typed `ApiResult`, ETag/304), Room (`cache` + user tables), cache-first repositories that revalidate lazily when the build changes and fall back to the cached copy offline.
- [x] Library, Book TOC (chapter/daf grid, complex tree, Parashot tab, versions), Reader (bidirectional paging from the schema, open at any ref, highlight, four layouts, font size, niqqud/cantillation, themes, segment sheet with bookmark/copy/share/footnotes), Search (ref jump through `/v1/resolve`), Saved, Settings.
- [x] Tests: 25 JVM unit tests (shared ref vectors on the Go fixture catalog, HTML parser, Hebrew, API with MockWebServer, cache logic, and contract tests on JSON recorded from the server, including prev/next computed in Kotlin vs the server's).
- Release APK: 8.4 MB universal (about 4.3 MB per ABI).
- Checked by hand on the emulator: library → Torah → Genesis grid → open at chapter 17, scrolling back into 16 (prepend keeps position), the bilingual layout with footnote markers, Search `Ber 2a:5` → Berakhot 2a with line 5 highlighted, history, and **offline**: with the server stopped and the app restarted, history reopens Genesis 16:13 and scrolls into 17 from the cache.
- Not done: Macrobenchmark scroll and startup targets (the emulator uses software GL under memory pressure, so its timings mean nothing; measure on a real phone), pinch-to-zoom, bundled Hebrew font, deep links.

**Exit:** you can browse to any book, open any section, and scroll up and down across the whole of Genesis and Berakhot without jank. Previously read sections open in airplane mode. Macrobenchmark meets the scroll target.

## Phase 4: Connections (M)
- [x] Builder: links from `links.bson` → slot intervals (both directions) plus per-slot counts. The report shows the fraction of resolved refs (target: at least 98%).
- [x] Server: `/links/{ref}` (grouped, `with_text`) and `/linkcounts/{section}`.
- [x] App: link-count dots, the Connections bottom sheet or side pane, inline commentary text, and opening a linked ref in the Reader.

**Status (2026-10-11): done; the sefaria.org comparison is partial (see below).**
- Build: 3.78 M links, 6.63 M records in `links.bin` (156 MB), +45 s of build time. **99.1% resolved** among links whose books are in the build; 544 k refs point at books left out on purpose (German-only text, dictionaries) and are counted as `links_outside_build`. The rest: 27.8 k out-of-range refs (bad data in the dump, e.g. `Genesis 48:26`), 406 malformed, 13 unknown titles.
- Ref model: numbering offsets (`index_offsets_by_depth`) for Zohar, Sulam on Zohar and Talmud Eser HaSefirot, in Go and Kotlin, with shared vectors. This fixed 58 k Zohar links and the Zohar's paragraph numbers in the reader.
- Links anchored to a whole section (e.g. `Berakhot 2a`) show on the section, not on each segment, and aren't counted per segment, as on sefaria.org.
- Server: `/v1/links/{ref}?with_text=1&book=` grouped as Commentary, Targum, top categories in TOC order, Quoting Commentary; each `/v1/text` section carries `link_counts`; `/v1/linkcounts/{ref}`. Genesis 1:1 (the most linked verse, 1,376 links) takes 6 ms.
- App: counts under each segment number; tapping a segment opens a sheet with bookmark/copy/share, footnotes and connections; a book expands to its texts (fetched per book); tapping a text opens it in the reader. Connections are cached like texts, so they work offline once seen.
- **Comparison with sefaria.org** on 20 refs (Tanakh, Talmud, Mishnah, halakhah, a commentary): Genesis 1:1 shows Rashi 3, Onkelos 1, Ramban 6, as on the site. Over the 20 refs, 69% of books appear on both sides and 81% of those have the same count. The rest is mostly newer data on the live site (books like Mechokekei Yehudah have no links in our 2025-09-21 dump) and dictionary links we don't build; only 91 links appear on our side alone.
- Not done: book order inside a group follows our heuristic TOC order, so Rashi isn't first among the commentaries; the tablet side pane (Phase 7).

**Exit:** tapping Genesis 1:1 shows Rashi, Ramban, Onkelos and others with correct counts, and the results match sefaria.org for 20 sampled refs.

## Phase 5: Offline packs (M)
- [x] Builder: per-book SQLite packs and a `/v1/packs` listing. (Changed: packs hold the API's responses under the app's cache keys, zlib per row, no zstd; the FTS table moves to Phase 6.)
- [x] App: download, verify, attach, delete, and "update available"; the Downloads tab with storage usage. (Changed: downloads run in the app scope with in-app progress, no WorkManager or notifications.)
- [x] Repository read order: pack → cache → network.

**Status (2026-10-11): done; exit check passed on the API 36 emulator.**
- `sefaria-pack` (new command, run after `sefaria-build`) writes all 6,504 packs in 202 s (619 MB peak memory): 3.1 GB in total, median 0.15 MB, 90% under 1.1 MB, largest Kaf HaChayim on OC (37 MB). Shulchan Arukh OC is 9.6 MB. Three sections over the API's 2,000-segment limit are skipped (Likutei Halakhot, Sefer HaMiddot); they fail online too.
- Server: `/v1/packs`, `/v1/b/{build}/packs/{file}` (immutable, `Range`). Go test checks every stored response is byte-identical to the handler's.
- App: download button with size and progress on the book page (cancel, retry, update, remove); Saved → Downloads with storage used. Downloads resume with `Range` and are verified by size and sha256 (MockWebServer tests); the pack store is tested on the emulator with a real pack. 35 JVM tests + 3 instrumented tests pass.
- **Exit check:** downloaded Shulchan Arukh OC, enabled airplane mode, cold-started the app: Saved → Downloads → OC opened at siman 1 and scrolled through siman 21 with no errors; link counts showed, a segment's connections listed (Commentary · 7), and expanding a book listed its refs with an "offline" note (their texts need the network unless cached).
- Not done: Wi-Fi-only setting, "downloaded" badge in the library, a linked book's texts from its own pack when both are downloaded, delta updates.

**Exit:** download Shulchan Arukh OC, enable airplane mode, and read, navigate and see its own outgoing links with no errors.

**Library files (2026-10-13), replacing packs** (SERVER_SPEC §7a, design in the "Sefaria data strategy" doc):
- `sefaria-library` writes one zlib file per book (64 KB blocks, one frozen 32 KB preset dictionary), named by its sha256 and unchanged across builds when the book is, plus one links file for the whole library. 6,504 books in 752.9 MB (packs: 5.1 GB) + 19.8 MB of links. `sefaria-check` reads every line and record back.
- App: downloads book files instead of packs; text, link counts, connections (also with text between downloaded books) and search all work offline from them. Offline search scans the text instead of FTS tables. `LibraryTest` checks the app's answers against the server's responses on the test corpus; 55 JVM tests pass.
- Checked on the API 36 emulator: downloaded Genesis (170 KB + 32 KB dictionary + 19.8 MB links file), stopped the server, then read Genesis 34 with link counts, opened 34:1's connections (All 146, Commentary 45, Targum 3, …) and searched "Shechem" (offline results from Genesis).
- Not done: signed manifest, phone-to-phone sharing, a faster pre-filter for the scan if large libraries need it.

**One builder (2026-10-13):** `sefaria-build` now runs every step (corpus, calendar, index, library, check) and moves `CURRENT` only when the check passes; `sefaria-calendar`, `-index`, `-library`, `-check` and `-pack` are gone, as are packs on the server and `/v1/linkcounts` (counts come in the text response).

## Phase 6: Search (M)
- [x] Builder: normalised FTS index (strip niqqud and cantillation, maqaf → space). (A separate command, `sefaria-index`, like `sefaria-pack`.)
- [x] Server: `/complete` and `/search` (filters, snippets, cursor paging), with rate limits.
- [x] App: a unified search field (ref jump first, then titles, then full text), filters, and offline search across downloaded packs.
- [ ] v2 (optional): Hebrew prefix-letter expansion and ranking tuning.

**Status (2026-10-12): built; server exit check passed.**
- `sefaria-index` writes `search.sqlite` (contentless FTS5, one table per language, default versions): 3.22 M Hebrew + 0.67 M English rows, 1.0 GB, 7.7 min on the internal SSD (12.5 min writing straight to the USB drive), 1.5 GB peak memory.
- Results come in a fixed library order instead of bm25 (SERVER_SPEC §6.6): texts before commentaries and targumim, each in TOC order, encoded in the rowid, so paging is a rowid cursor and filters are rowid ranges.
- **Exit check:** `בראשית ברא` → Genesis 1:1 first; `/v1/complete?q=Ber 2a` → Berakhot 2a as the first item. Load test (40 queries × category filters, 30% second pages, 8 concurrent clients, warm cache, M-series laptop): p50 2.8 ms, **p95 29 ms**, p99 91 ms. Slowest: phrases of very common words inside a sparse category (`"the the"` in Talmud, 60 ms alone). With the laptop short on memory (Gradle daemons running) p95 rose to 196 ms; a cold page cache wasn't measured.
- Rate limit: 5 requests/s per client, burst 30 (`-rate-limit 0` turns it off for load tests).
- App: completions as you type, a results screen (Hebrew/English and category chips, infinite scroll), "search in this book", and offline search over downloaded packs, which now carry the book's FTS tables. The normaliser is ported to Kotlin and checked against shared vectors.
- Not done: Hebrew prefix letters (v2), recent searches, local ref parsing for completion offline, other versions than the defaults.

**Exit:** `בראשית ברא` finds Genesis 1:1 first. `Ber 2a` jumps straight to the daf. p95 under 150 ms.

## Phase 6b: Search v2 (M–L)
Design: SERVER_SPEC §6.6a and §7a (book index files), APP_SPEC §4.5. The design was decided on 2026-10-14 after measurements on the full corpus:
- 52% of Hebrew tokens are a prefix letter plus another word.
- Sefaria's `word_form` covers 82% of Hebrew tokens.
- Weighting its readings by refs separates בשבת (ב + שבת) from משה (not מ + שה).
- Per-book block indexes cost about 13% of the library.

- [x] Query test set: `internal/search/testdata/queries.tsv`, with must-hit and must-not refs. (A first draft of 59 lines plus 2 known gaps, written from memory of the sources; still to be checked by hand and grown past 60 Hebrew queries.)
- [x] Builder: the `lexicon` step writes `hebrew_forms.tsv` from `word_form` and `lexicon_entry` (ref-weighted readings, legal prefix chains, the 50% rule, all forms), with a report of its coverage per category.
- [x] Shared matcher (`search.Match`): verification, the match kind per word, and snippets. Vectors are shared with the app.
- [x] Server:
  - expansion and verification in `/v1/search`;
  - ranking (match kind, idf, proximity, length, link prior) under a candidate cap, with prior buckets in the rowid;
  - repeated `book`/`category` scope;
  - the `expand`, `forms`, `drop` and `order` parameters, and `match`/`forms`/`total` in the response.
- [x] Library: a `.sfi` index file per book (block postings keyed by truncated hashes) and the forms table in the manifest. The check step verifies that every index lists exactly the words of its book.
- [x] App:
  - download index files with books, and the forms table once;
  - offline search over candidate blocks, in two tiers;
  - the scope picker, form chips and the "all forms" toggle.

**Exit:**
- Every query in the test set passes on the server.
- `/v1/search` p95 stays under 150 ms with expansion and ranking (same load test as Phase 6).
- On the test corpus, the app's offline hits equal the server's `order=library` hits for every test query (`LibraryTest`).
- Index files add at most 15% to the library's size.
- An offline search of a common word across the Talmud, Shulchan Arukh and Mishnah Berurah answers in under 300 ms on a laptop JVM.

**Status (2026-10-14): built; exit checks pass, except p95 on 2 cores.** Details are in SERVER_SPEC §6.6a and §7a and APP_SPEC §4.5 and §10a.
- `lexicon` step: 45 s and 1.0 GB peak. `hebrew_forms.tsv` has 99,929 words and 4.4 MB, covering 83.3% of Hebrew tokens. Readings weighted by refs keep משה from matching שה and כהן from matching הן.
- **Server:**
  - expansion (only a phrase's first word takes forms), verification with `search.Match`, ranking (BM25-style with kind weights, proximity, and link and text priors that multiply), two-tier library order, and repeated scope;
  - the index is rebuilt as format 2 (prior buckets in the rowid, idf tables): 1.06 GB, 12.7 min;
  - `Normalize` has fast paths (2.4×, the same output on 770 k sampled segments); Latin diacritics fold as in the app.
- **Test set:** 59 of 59 pass; 2 known gaps are full against defective spelling (שיעור / שִׁעוּר). Tuning against it moved the priors from added to multiplied, set b = 0.3, and replaced bucket-level link priors with per-slot counts.
- **Latency** (8 clients, the Phase 6 mix):
  - ranked p95 84 ms on all laptop cores, **200 ms on 2 cores** (`GOMAXPROCS=2`), over the 150 ms target for a 2-vCPU VPS under that load;
  - library order p95 25 ms;
  - a single ranked query takes 40–120 ms on 2 cores; the worst case is a phrase of very common words (about 450 ms, FTS5's own cost).

  Options are in SERVER_SPEC §6.6a. Heap is 186 MB.
- **Library:** index files 109.6 MB, **14.6%** of the book files (200 MB before bit-coding the postings); forms table 0.96 MB.
- **App:** 60 JVM tests pass. They cover the shared match vectors, the forms table read from a file, every index word found in its block, a hash equal to Go's, and offline hits equal to the server's library-order responses (forms, all forms, dropped forms, exact only, a two-book scope).
  - Offline, across 43 big books (Bavli, Shulchan Arukh, Mishnah Berurah), the first page of 20 hits takes 5–41 ms warm and 109 ms at most cold, on a laptop JVM. Index files make reading a tier to its end about 10× faster (מוקצה: 0.11 s against 1.08 s).
- Not done:
  - checked by hand on the emulator;
  - the test set checked by hand;
  - spelling variants, abbreviations and divine names;
  - recent scopes;
  - the 2-core p95.

## Phase 7: Today, polish, release (M)
- [x] Builder and server: `/calendar` from the dump's calendar collections (Israel and diaspora). (`sefaria-calendar` writes `calendar.json`; SERVER_SPEC §6.7.)
- [x] App: Today on Home (no separate tab), with Israel/diaspora and haftarah-custom settings; the coming week is cached for offline use.
- [ ] App: alt structures (Parashot) in Book TOC, version picker, tablet two-pane, themes, accessibility pass, baseline profiles.
- [ ] Licensing: per-version attribution in the UI, an About screen, and a decision on CC-BY-NC versions. Pick an app name that isn't "Sefaria".
- [ ] Play Store: signing, privacy policy (no data collected), and a closed test track.

**Exit:** a closed beta with real users. The crash-free rate is above 99.5%.

## Later (unscheduled)
- Account and sync of bookmarks and notes (would be the first stateful server component; keep it a separate service).
- Lexicon and dictionary popups (`lexicon_entry`, `word_form` are in the dump).
- Topics, source sheets, and audio.
- Home-screen widget for Daf Yomi or Parasha.
- iOS (if the ref and text core moves to Kotlin Multiplatform).

---

## Risks and mitigations
| Risk | Mitigation |
|---|---|
| The ref model's edge cases (complex books, default nodes, odd link refs) consume the schedule | Test vectors first; the build report counts failures instead of crashing; allow a small, explicit unresolved-ref budget |
| The data lives on a USB drive and the laptop is low on disk | The dev subset dataset (P0); the builder streams input, and output can go to the drive |
| Version-selection heuristics pick a bad default | The report lists every choice, `fixups.go` overrides, and users can switch versions in the app |
| License constraints (NC) | License metadata is kept from day one, with a builder flag to exclude by license |
| Server and app drift on the contract | JSON fixtures recorded from the server are the app's contract tests; there's a shared ref vector file |
| Scope creep toward full sefaria.org parity | Non-goals are listed in both specs; "Later" holds everything else |
