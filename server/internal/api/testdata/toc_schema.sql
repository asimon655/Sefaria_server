-- /v1/toc.sqlite (SERVER_SPEC §6.3.3). The app copies toc_node as is into its Room table of the
-- same name, so a change here is a change of user_version and of the app's TocNode entity.
PRAGMA user_version = 1;
CREATE TABLE meta(key TEXT PRIMARY KEY NOT NULL, value TEXT NOT NULL);
CREATE TABLE toc_node(
  id INTEGER PRIMARY KEY NOT NULL, -- pre-order position
  parent INTEGER,                  -- NULL at the top
  kind TEXT NOT NULL,              -- 'category' | 'book'
  en TEXT NOT NULL, he TEXT NOT NULL,
  title TEXT NOT NULL,             -- books only
  desc_en TEXT NOT NULL, desc_he TEXT NOT NULL,
  short_en TEXT NOT NULL, short_he TEXT NOT NULL,
  dependent INTEGER NOT NULL DEFAULT 0 -- books only: a commentary or targum
);
