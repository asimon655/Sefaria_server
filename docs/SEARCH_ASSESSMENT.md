# Search Assessment

_Date: 2026-10-18. Build 2025-09-21-20261013T2345. Server run locally on the laptop from the USB drive (`-rate-limit 0`); the app's offline search run on a laptop JVM over the real library files._

## TL;DR

- **Offline matches the server exactly.** For 91 queries over 121 real books, the app's offline hits, match kinds and snippets equal the server's `order=library` hits.
- **Offline search doesn't scale to a big library.** With everything downloaded (6,470 books), every page costs about 530 ms before any text is read, a query with no hits takes about 5 s, and a phrase of common words takes 5.6 s for its first page. These are laptop numbers, so a phone will be slower.
- **One bug can break offline search completely.** 34 books (Jerusalem Talmud Shekalim and 33 volumes of Tosefta Kifshutah) have `alt_structs` with a `null` value. The app can't decode them. If one of them is downloaded, every offline search throws.
- **Online, the main gaps are:**
  - the ref jump is lost when Enter is pressed before completions arrive;
  - abbreviations collide with real words (ר"ע → רע, "evil");
  - `ה'` doesn't find `יהוה`;
  - common Hebrew prefixes (`שב*`) time out with a 503;
  - several common ways of typing a ref aren't recognised.
- **Offline, there is no ref jump or completion at all**, and results come in library order, so the same query gives a different first screen online and offline.

## What was run

| Test | Result |
|---|---|
| App JVM tests (`./gradlew testDebugUnitTest`) | 72 pass, 3 benches skipped (they need real data) |
| Go `internal/search`, `internal/api` | pass |
| `TestQueries` on the full build (59 + 2 known gaps) | 59 pass; both gaps still fail |
| **New:** `SearchAssessment` (app, gated by env) on 121 books, 91 queries (queries.tsv + 30 typed-like-a-user queries) | 91 / 91 equal to the server, snippets included |
| `SearchAssessment` on the whole library (6,470 books), 30 queries, cold and then warm | 29 / 30 equal (the 1 difference is a book left out on purpose, see bug 1); timings below |
| Completion, resolve, ranked search and edge inputs against the server (script) | below |

`SearchAssessment` runs the app's own `SearchRepository` with its API pointed at a closed port, so it takes the real offline path: the fallback, TOC ordering, tiers and cursor paging. `LibraryTest` re-implements that paging and only covers a 4-book fixture. To rerun:

```sh
# server: go run ./cmd/sefaria-server -addr 127.0.0.1:8080 -rate-limit 0
SEFARIA_LIBRARY=/Volumes/KINGSTON/sefaria_dev/corpus/<build>/library SEFARIA_SERVER=http://127.0.0.1:8080 \
SEFARIA_REPORT=/tmp/report.md ./gradlew testDebugUnitTest --tests '*SearchAssessment*' --rerun
# whole library: add SEFARIA_BOOKS=all SEFARIA_EXTRA_ONLY=1; cold then warm: SEFARIA_REPEAT=1
```

## 1. Bugs

1. **Null alt structures break 34 books.** The server sends `"alt_structs": {"Daf Yomi": null, ...}` for Jerusalem Talmud Shekalim, and `"Pages": null` for 33 Tosefta Kifshutah books. `BookDto.altStructs` is `Map<String, List<AltNodeDto>>`, so decoding fails.
   - Online, `Api` turns the failure into `BadResponse`, so the book won't open.
   - Downloaded, `CachedFetcher.get` decodes the book file's JSON outside any try (Repositories.kt:98), so the exception escapes.
   - `SearchRepository.offline` loads every downloaded book, so **one such book downloaded makes every offline search throw.**
   - Fix: drop null alt structs in the builder; make the DTO tolerate nulls; catch decode errors in `CachedFetcher`. Add these books to the contract tests.
2. **Offline overhead grows with the library on every page.**
   - On each page, `SearchRepository.offline` walks the TOC and calls `library.book()` twice for every downloaded book: once to sort out commentaries, once to search.
   - `LibraryRepository` keeps only 24 decoded books, so with a large library each page decodes thousands of book JSONs again.
   - Measured warm, with "Moses" (hits in Exodus): 12 ms with 121 books, 530 ms with 6,470. Pauses of 3–4 s that come and go look like GC.
   - Fix: compute the ordered book list, with each book's commentary flag, once per installed set and TOC build. The links-file header already holds every book's `dependence` and categories.
3. **Common Hebrew prefixes fail online.** `שב*` and `של*` return `503 search_failed` (context deadline exceeded) after 2 s on every try; `order=library` answers them in about 1 s. The app shows an error. It doesn't fall back offline either, because it only does that on network errors.
4. **Enter before completions arrive skips the ref jump.** `SearchBox` opens the ref only if completions for this exact text have already arrived (SearchBox.kt:129). Typing `Ber 2a` quickly and pressing Enter runs a full-text search for "Ber 2a" instead (ranked junk: Shulchan Arukh OC 215:1, …).

## 2. Online search

**Completions** (`/v1/complete`, all about 1 ms warm). These work: `Ber 2a`, `ברכות ב.`, `ברכות ב׳`, `ברכות ב ע"א`, `בר' א`, `שו"ע או"ח א`, `SA OC 1`, `OC 1`, `Tehillim 23`, `Kidushin 40b`, `Brachot`, `רמב"ם הלכות שבת א`. These find nothing:

| Typed | Expected |
|---|---|
| `ברכות דף ב` | Berakhot 2a (the word "דף") |
| `בראשית פרק א` | Genesis 1 (the word "פרק") |
| `Gn 1` | Genesis 1 |
| `רש"י בראשית א א`, `Rashi Genesis 1:1` | Rashi on Genesis 1:1 (no "on") |
| `Mishneh Torah Sabbath 1` | Mishneh Torah, Sabbath 1 (no comma) |
| `Rambam Shabbat 1` | Mishneh Torah, Sabbath 1 |
| `פרשת נח`, `Noach` | the parasha (alt structure); `נח` lists Nahum first |
| `x` | lists "B'Mareh HaBazak Volume X": one letter matching a title word is noise |

**Ranked full text.** Warm, a query takes 5–50 ms. The first query that touches cold pages of `search.sqlite` on the USB drive took 0.4–1.0 s; that won't matter on an SSD. Quality problems, roughly by impact:

- **Abbreviations collide with words.** Gershayim are dropped, so `ר"ע` searches `רע` and finds Genesis 6:5 ("evil") and Leviticus 27:10. `ק"ש`, `ע"ז` and `ר"ה` hit the same problem. Also `רבי עקיבא`, `ר' עקיבא` and `ר"ע` get 804, 67 and 731 candidates with no overlap in their top 5.
- **The divine name:** `ה' אחד` misses Deuteronomy 6:4 (Bereshit Rabbah comes first), because `ה'` doesn't match `יהוה`.
- **Spelling variants** (known gaps): `שיעור`/`שעור` and `המקיים`/`המקים`. In the second case the Mishnah scope then fills up with "Mishnat Eretz Yisrael … Bibliography" segments.
- **Front matter and modern essays rank high:** "Introductions to Amoraic Literature" for `ברכות ב.`, and "What is the Talmud" for `שולחן ערוך`. Bibliographies and introductions could get a lower prior.
- **English variants** aren't joined: `Shabbat` 555 candidates, `Sabbath` 554 with different top hits, and `Shabat` only 17. The same happens with `Chanukah`/`Hanukkah`, `Akiva`/`Akiba`, `Moses`/`Moshe` and `tefillin`/`phylacteries`. Nothing suggests a correction.
- **Small notes:** `אמר רבי יוחנן`'s top 5 are all Jerusalem Talmud. `יהוה` reaches the 2,000-candidate cap. Bold in snippets includes punctuation (`<b>(בראשית</b>`).

**Edge inputs** are handled: `*`, a lone `"`, spaces, `<b>` and `&amp;` give 400; unbalanced quotes work; 300 letters give no hits in 2 ms; 40 repeats of a word take 77 ms.

## 3. Offline search

**Correctness:** parity holds on real data. All 91 queries match the server's library order, including:

- the forms, all forms, dropped forms and exact-only options;
- scopes (book, category, both);
- English, niqqud and maqaf;
- `word*` prefixes;
- snippets.

**Speed, 121 books** (Torah, Psalms, Mishnah, Bavli, Shulchan Arukh, Mishnah Berurah, Rashi on Torah, Tanchuma, …; 31 MB). First page: median 21 ms, p90 131 ms. Slow ones:

| Query | First page |
|---|---|
| `"אם אין אני לי מי לי"` (all common words) | 1.2 s |
| `"Let there be light"` | 0.75 s |
| `"אלו דברים שאין להם שיעור"` (1 hit) | 0.33 s |
| `"על שלשה דברים העולם עומד"` | 0.32 s |

**Speed, the whole library** (6,470 books, 716 MB), warm pass:

| | First page | 60 hits |
|---|---|---|
| Typical (`תפילין`, `רבי עקיבא`, `Moses`) | 0.53–0.6 s | 1.6 s |
| Zero hits (`קקקקק`) | 4.9 s | — |
| `תפי*` (a prefix reads every block) | 4.0 s | 5.5 s |
| `"אם אין אני לי מי לי"` | 5.6 s | 14.3 s |

Most of the typical cost is the per-page overhead (bug 2). The rest comes from three things:

- every book's index is looked up on every query, which is 6,470 file reads for a word that is rare or missing;
- `word*` has no index path;
- phrases of common words pick almost every block.

A phone will be several times slower than this laptop (not measured).

**Behaviour gaps:**

- **No ref jump and no title completion offline.** `/v1/complete` fails, the error is hidden, and only "Search texts for …" shows. Pressing Enter on `בראשית א` searches the text for it. The links file already holds every book's titles and schema, enough to parse refs locally for the whole library.
- **Library order offline vs ranked online.** The same query opens on different results: `tefillin` → Mishnah Kelim 16:7 offline, Mishneh Torah, Tefillin 4:13 online; `שבת` → Genesis 2:3 vs Mishnah Pesachim 6:2; `Rabbi Akiva` → Mishnah Berakhot 4:3 vs Bava Kamma 8:6.
- **No fallback when the server errs.** The fallback happens only on network errors, not on 5xx or timeouts (see bug 3), and only for the first page.

## 4. Suggested order of work

1. **Bugs 1–4.** Each is small and has a clear fix.
2. **Make offline cost depend on the hits, not the library size:**
   - the cached book order (bug 2);
   - a small library-wide "which books contain this word hash" filter, so a rare word skips most books without opening their indexes (could live in the manifest or one extra file);
   - a time budget per page that returns what it has, with a "continue searching" row.
3. **Offline ref jump and completion** from the links-file titles and the app's ref parser. This is the most-used search action, and it fails completely offline today.
4. **Completion coverage:** `דף`/`פרק` keywords, comma-less titles, "Rashi Genesis" without "on", parasha names, and short abbreviations (`Gn`).
5. **Query quality:**
   - abbreviation handling: at least, don't let `ר"ע` match `רע`; better, expand to `רבי עקיבא` from a list built from the corpus;
   - `ה'` ↔ `יהוה`;
   - English variant spellings;
   - a lower prior for bibliographies and introductions.
6. **Optional:** a light local ranking offline (idf from the book indexes' block counts plus the server's kind weights), so online and offline first screens look alike.

Raw reports from this run: `/private/tmp/claude-501/-Users-asimon-AndroidStudioProjects-Sefaria/1d2b3637-85da-4bb9-a0d6-594d9f60955d/scratchpad/offline-report.md` (121 books), `/private/tmp/claude-501/-Users-asimon-AndroidStudioProjects-Sefaria/1d2b3637-85da-4bb9-a0d6-594d9f60955d/scratchpad/offline-full-report.md` (whole library, cold then warm), `/private/tmp/claude-501/-Users-asimon-AndroidStudioProjects-Sefaria/1d2b3637-85da-4bb9-a0d6-594d9f60955d/scratchpad/online-report.md`.
