package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"

	_ "modernc.org/sqlite" // pure Go SQLite (FTS5 included): no cgo, so the binary is static
)

const schema = `
create table if not exists correspondents(
  id integer primary key, name text not null unique collate nocase);
create table if not exists tags(
  id integer primary key, name text not null unique collate nocase);
create table if not exists documents(
  id integer primary key,
  title text not null, content text not null default '',
  sha256 text not null unique, original_name text, mime text,
  stored_path text not null, thumb_path text, pages integer default 1,
  added text not null, doc_date text, due_date text, tax_year text,
  correspondent_id integer references correspondents(id) on delete set null,
  doc_type text default 'Other', amount real, reference text, notes text default '',
  ocr_method text default 'none', uk_meta text default '{}', source text default 'upload',
  reviewed integer not null default 0,
  physical text not null default 'unknown',
  physical_at text, verified_at text, mirror_path text,
  review_on text, archived integer not null default 0,
  deep integer not null default 0, edited integer not null default 0,
  owner_id integer, shared integer not null default 0, person text, keys_v integer not null default 0, paid_on text);
create table if not exists doc_keys(
  document_id integer not null references documents(id) on delete cascade,
  kind text not null, key text not null, label text not null, primary key(document_id, kind, key));
create index if not exists ix_doc_keys on doc_keys(kind, key);
create table if not exists suggestion_dismissed(user_id integer not null, id text not null, primary key(user_id, id));
create table if not exists direct_debits(
  owner_id integer not null, correspondent_id integer not null references correspondents(id) on delete cascade,
  primary key(owner_id, correspondent_id));
create table if not exists users(
  id integer primary key, username text not null unique collate nocase, name text not null,
  pass_hash text not null, admin integer not null default 0, disabled integer not null default 0,
  totp_secret text, totp_pending text, totp_last integer not null default 0, created text not null,
  weak integer not null default 0);
create table if not exists sessions(
  token_hash text primary key, user_id integer not null,
  seen integer not null, expires integer not null);
create table if not exists devices(
  token_hash text not null, user_id integer not null references users(id) on delete cascade, seen integer not null,
  primary key(token_hash, user_id));
create table if not exists signins(id integer primary key, ts text not null, username text, ip text, what text);
create table if not exists document_tags(
  document_id integer references documents(id) on delete cascade,
  tag_id integer references tags(id) on delete cascade,
  primary key(document_id, tag_id));
create table if not exists collections(
  id integer primary key, name text not null unique collate nocase,
  kind text not null default 'collection', note text default '',
  created text not null, sorted_at text, owner_id integer);
create table if not exists collection_documents(
  collection_id integer references collections(id) on delete cascade,
  document_id integer references documents(id) on delete cascade,
  primary key(collection_id, document_id));
create table if not exists collection_keys(
  collection_id integer not null references collections(id) on delete cascade,
  kind text not null, key text not null, auto integer not null default 0, primary key(collection_id, kind, key));
create table if not exists rules(
  id integer primary key, name text not null, keywords text not null,
  match_all integer not null default 0, tags text default '', correspondent text default '',
  doc_type text default '', enabled integer not null default 1, collection text default '');
create table if not exists settings(key text primary key, value text);
create table if not exists events(
  id integer primary key, ts text not null, document_id integer, title text, action text, detail text, owner_id integer);
create index if not exists ix_cd_doc on collection_documents(document_id);
create index if not exists ix_dt_tag on document_tags(tag_id);
create index if not exists ix_docs_date on documents(doc_date);
create index if not exists ix_docs_due on documents(due_date);
create index if not exists ix_docs_ty on documents(tax_year);
create virtual table if not exists docs_fts using fts5(
  title, content, notes, correspondent, tokenize='porter unicode61 remove_diacritics 2');
create virtual table if not exists docs_fts_words using fts5vocab(docs_fts,'row');
`

// Q is what both *sql.DB and *sql.Tx offer, so helpers work in either.
type Q interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func openDB() (*sql.DB, error) {
	q := url.Values{}
	q.Set("_txlock", "immediate") // take the write lock up front: read-then-write transactions can't hit a stale-snapshot SQLITE_BUSY
	for _, p := range []string{"busy_timeout(30000)", "journal_mode(WAL)", "foreign_keys(1)", "synchronous(NORMAL)", "cache_size(-8000)"} {
		q.Add("_pragma", p)
	}
	db, err := sql.Open("sqlite", "file:"+dbPath()+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4) // bounded: each connection holds its own page cache
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	// upgrade databases created before the mirror feature
	rows, err := db.Query("pragma table_info(documents)")
	if err != nil {
		return nil, err
	}
	has, hasReview := false, false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err == nil {
			has = has || name == "mirror_path"
			hasReview = hasReview || name == "review_on"
		}
	}
	rows.Close()
	if !has {
		if _, err := db.Exec("alter table documents add column mirror_path text"); err != nil {
			return nil, err
		}
	}
	if !hasReview { // upgrade: review-by date + archive flag
		if _, err := db.Exec("alter table documents add column review_on text"); err != nil {
			return nil, err
		}
		if _, err := db.Exec("alter table documents add column archived integer not null default 0"); err != nil {
			return nil, err
		}
	}
	for _, c := range []string{"deep", "edited"} { // upgrade: quick-read-then-deep-read, and 'the user has changed the details'
		if has, err := tableHasColumn(db, "documents", c); err != nil {
			return nil, err
		} else if !has {
			if _, err := db.Exec("alter table documents add column " + c + " integer not null default 0"); err != nil {
				return nil, err
			}
		}
	}
	for _, c := range [][3]string{ // upgrade: accounts and "whose is this"
		{"documents", "owner_id", "integer"}, {"documents", "shared", "integer not null default 0"}, {"documents", "person", "text"}, {"documents", "keys_v", "integer not null default 0"}, {"documents", "paid_on", "text"}, {"users", "weak", "integer not null default 0"},
		{"collections", "owner_id", "integer"}, {"events", "owner_id", "integer"},
	} {
		if has, err := tableHasColumn(db, c[0], c[1]); err != nil {
			return nil, err
		} else if !has {
			if _, err := db.Exec("alter table " + c[0] + " add column " + c[1] + " " + c[2]); err != nil {
				return nil, err
			}
		}
	}
	if hasCol, err := tableHasColumn(db, "rules", "collection"); err != nil {
		return nil, err
	} else if !hasCol { // upgrade: rules can file documents into a collection
		if _, err := db.Exec("alter table rules add column collection text default ''"); err != nil {
			return nil, err
		}
	}
	if err := dropOldTaxYears(db); err != nil {
		return nil, err
	}
	if err := dateOldTitles(db); err != nil {
		return nil, err
	}
	if err := catchUp(db); err != nil {
		return nil, err
	}
	if err := startBills(db); err != nil {
		return nil, err
	}
	return db, nil
}

func tableHasColumn(db *sql.DB, table, col string) (bool, error) {
	rows, err := db.Query("pragma table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk) == nil && name == col {
			return true, nil
		}
	}
	return false, nil
}

// tx runs fn in a transaction (commit on success, rollback on error).
func tx(db *sql.DB, fn func(*sql.Tx) error) error {
	t, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	if err := fn(t); err != nil {
		_ = t.Rollback()
		return err
	}
	return t.Commit()
}

func reindex(q Q, id int64) error {
	if _, err := q.Exec("delete from docs_fts where rowid=?", id); err != nil {
		return err
	}
	_, err := q.Exec(`insert into docs_fts(rowid,title,content,notes,correspondent)
		select d.id,d.title,d.content,d.notes,coalesce(c.name,'')
		from documents d left join correspondents c on c.id=d.correspondent_id where d.id=?`, id)
	return err
}

func getSetting(q Q, key string) string {
	var v sql.NullString
	if err := q.QueryRow("select value from settings where key=?", key).Scan(&v); err != nil {
		return ""
	}
	return v.String
}

func setSetting(q Q, key, value string) error {
	_, err := q.Exec("insert into settings(key,value) values(?,?) on conflict(key) do update set value=excluded.value", key, value)
	return err
}

func getOrCreate(q Q, table, name string) (int64, error) {
	var id int64
	err := q.QueryRow("select id from "+table+" where name=? collate nocase", name).Scan(&id)
	if err == nil {
		return id, nil
	}
	res, err := q.Exec("insert into "+table+"(name) values(?)", name)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func addTag(q Q, docID int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil
	}
	id, err := getOrCreate(q, "tags", name)
	if err != nil {
		return err
	}
	_, err = q.Exec("insert or ignore into document_tags values(?,?)", docID, id)
	return err
}

func setTags(q Q, docID int64, names []string) error {
	if _, err := q.Exec("delete from document_tags where document_id=?", docID); err != nil {
		return err
	}
	for _, n := range names {
		if err := addTag(q, docID, n); err != nil {
			return err
		}
	}
	return nil
}
