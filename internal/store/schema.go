package store

import (
	"fmt"
	"regexp"
	"strings"
)

// column is one column as the Java server's ORM created it.
type column struct {
	name    string
	typ     string // MySQL type, lower case, as SHOW CREATE TABLE prints it (display widths left out)
	notNull bool
	auto    bool
}

type table struct {
	name    string
	columns []column
	pk      string
}

func c(name, typ string) column  { return column{name: name, typ: typ} }
func nn(name, typ string) column { return column{name: name, typ: typ, notNull: true} }
func autoID(name string) column  { return column{name: name, typ: "int", notNull: true, auto: true} }
func dates() []column            { return []column{nn("created_at", "timestamp"), nn("updated_at", "timestamp")} }
func cols(cs ...[]column) []column {
	var out []column
	for _, x := range cs {
		out = append(out, x...)
	}
	return out
}
func one(cs ...column) []column { return cs }

// schema is the exact layout the Java server's automigration produces (table prefix pastefy_).
var schema = []table{
	{name: "auth_keys", pk: "id", columns: cols(one(
		autoID("id"),
		c("key", "varchar(60)"),
		c("access_token", "varchar(255)"),
		c("refresh_token", "varchar(255)"),
		c("user_id", "varchar(8)"),
		c("type", "enum('API','USER','ACCESS_TOKEN')"),
		c("scopes", "text"),
		c("remember", "tinyint(1)"),
		c("expires_at", "timestamp"),
		c("last_used_at", "timestamp"),
	), dates())},
	{name: "background_jobs", pk: "key", columns: cols(one(
		nn("key", "varchar(255)"),
		c("type", "enum('PASTE_AI_INFO')"),
		c("entity_id", "int"),
		c("source_version", "int"),
		c("prompt_version", "int"),
		c("status", "enum('PENDING','RUNNING','DONE','FAILED')"),
		c("attempts", "int"),
		c("available_at", "timestamp"),
		c("lease_until", "timestamp"),
		c("lease_token", "varchar(64)"),
		c("last_error", "varchar(2048)"),
	), dates())},
	// A deleted paste whose removal from Elasticsearch failed, kept until a retry removes the search copy
	{name: "elastic_pending_deletes", pk: "id", columns: cols(one(
		autoID("id"),
		c("paste_id", "int"),
	), dates())},
	{name: "folder", pk: "id", columns: cols(one(
		autoID("id"),
		c("key", "varchar(8)"),
		c("name", "text"),
		c("user_id", "varchar(8)"),
		c("parent", "text"),
	), dates())},
	{name: "notification", pk: "id", columns: cols(one(
		autoID("id"),
		c("message", "text"),
		c("user_id", "varchar(8)"),
		c("url", "text"),
		c("already_read", "tinyint(1)"),
		c("received", "tinyint(1)"),
	), dates())},
	{name: "password_reset_codes", pk: "id", columns: cols(one(
		autoID("id"),
		c("user_id", "varchar(8)"),
		c("code_hash", "varchar(64)"),
		c("expires_at", "timestamp"),
		c("attempts", "int"),
	), dates())},
	// The Java ORM marked paste_id as the (auto-increment) key; values are always set to the paste's id
	{name: "paste_ai_info", pk: "paste_id", columns: cols(one(
		autoID("paste_id"),
		c("source_paste_version", "int"),
		c("prompt_version", "int"),
		c("provider", "varchar(30)"),
		c("model", "varchar(100)"),
		c("description", "varchar(1000)"),
		c("tags_json", "text"),
		c("warnings_json", "text"),
		c("dangerous", "tinyint(1)"),
		c("max_severity", "int"),
		c("suggested_filename", "varchar(255)"),
		c("generated_at", "timestamp"),
	), dates())},
	{name: "paste_comments", pk: "id", columns: cols(one(
		autoID("id"),
		c("paste", "varchar(8)"),
		c("user_id", "varchar(8)"),
		c("content", "varchar(2000)"),
		c("parent_id", "int"),
		c("line_from", "int"),
		c("line_to", "int"),
	), dates())},
	{name: "paste_files", pk: "id", columns: cols(one(
		autoID("id"),
		c("paste", "varchar(8)"),
		c("file_name", "varchar(255)"),
		c("content_type", "varchar(127)"),
		c("detected_type", "varchar(32)"),
		c("size", "bigint"),
		c("sha256", "varchar(64)"),
		c("storage_path", "varchar(255)"),
	), dates())},
	{name: "paste_stars", pk: "id", columns: one(
		autoID("id"),
		c("paste", "varchar(8)"),
		c("user_id", "varchar(8)"),
	)},
	{name: "paste_tags", pk: "id", columns: one(
		autoID("id"),
		c("paste", "varchar(8)"),
		c("tag", "varchar(30)"),
	)},
	{name: "pastes", pk: "id", columns: one(
		c("folder", "varchar(8)"),
		c("expire_at", "timestamp"),
		c("created_at", "timestamp"),
		c("updated_at", "timestamp"),
		autoID("id"),
		c("key", "varchar(8)"),
		c("title", "text"),
		c("content", "longtext"),
		c("user_id", "varchar(8)"),
		c("forked_from", "varchar(8)"),
		c("encrypted", "tinyint(1)"),
		c("type", "enum('PASTE','MULTI_PASTE','FILE')"),
		c("visibility", "enum('UNLISTED','PUBLIC','PRIVATE')"),
		c("storage_type", "enum('DATABASE','S3','HTTP')"),
		c("version", "int"),
		c("indexed_in_elastic", "tinyint(1)"),
		c("length", "int"),
		c("hash", "varchar(64)"),
	)},
	{name: "public_paste_engagements", pk: "id", columns: cols(one(
		autoID("id"),
		c("paste_id", "int"),
		c("score", "int"),
	), dates())},
	{name: "shared_pastes", pk: "id", columns: cols(one(
		autoID("id"),
		c("user_id", "varchar(8)"),
		c("target_id", "varchar(8)"),
		c("paste", "text"),
	), dates())},
	{name: "tag_listing", pk: "tag", columns: one(
		nn("tag", "varchar(30)"),
		c("display_name", "text"),
		c("image_url", "text"),
		c("description", "text"),
		c("website", "text"),
		c("icon", "text"),
		c("paste_count", "int"),
	)},
	{name: "users", pk: "id", columns: cols(one(
		nn("id", "varchar(8)"),
		c("name", "text"),
		c("unique_name", "varchar(33)"),
		c("email", "text"),
		c("avatar", "text"),
		c("auth_id", "varchar(455)"),
		c("auth_provider", "enum('INTERAAPPS','GOOGLE','GITHUB','TWITCH','OIDC','DISCORD','MICROSOFT','LOCAL')"),
		c("type", "enum('USER','ADMIN','BLOCKED','AWAITING_ACCESS')"),
		c("password_hash", "varchar(255)"),
		c("time_zone", "varchar(64)"),
	), dates())},
}

func (col column) mysqlDef() string {
	s := "`" + col.name + "` " + strings.ToUpper(col.typ[:strings.IndexAny(col.typ+"(", "(")]) + col.typ[strings.IndexAny(col.typ+"(", "("):]
	if col.notNull {
		s += " NOT NULL"
	} else {
		s += " NULL"
	}
	if col.auto {
		s += " AUTO_INCREMENT"
	}
	return s
}

func (col column) sqliteType() string {
	switch {
	case strings.HasPrefix(col.typ, "int"), strings.HasPrefix(col.typ, "tinyint"), strings.HasPrefix(col.typ, "bigint"):
		return "INTEGER"
	case col.typ == "timestamp":
		return "DATETIME"
	default:
		return "TEXT"
	}
}

var displayWidth = regexp.MustCompile(`^(int|bigint|smallint|mediumint)\(\d+\)`)

// normalizeType makes MySQL and MariaDB column types comparable (int(11) and int are the same type).
func normalizeType(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	t = displayWidth.ReplaceAllString(t, "$1")
	return t
}

// Migrate creates missing tables and columns and brings existing columns to the expected type, as the Java
// server's automigration did (PASTEFY_AUTOMIGRATE, default true). Existing data is kept.
func (d *DB) Migrate() error {
	if d.Driver == "sqlite" {
		return d.migrateSQLite()
	}
	existing := map[string]bool{}
	var names []string
	if err := d.X.Select(&names, "SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()"); err != nil {
		return err
	}
	for _, n := range names {
		existing[strings.ToLower(n)] = true
	}
	for _, t := range schema {
		full := TablePrefix + t.name
		if !existing[full] {
			var defs []string
			for _, col := range t.columns {
				defs = append(defs, col.mysqlDef())
			}
			defs = append(defs, "PRIMARY KEY (`"+t.pk+"`)")
			if _, err := d.X.Exec("CREATE TABLE `" + full + "` (" + strings.Join(defs, ",") + ") DEFAULT CHARSET=utf8mb4"); err != nil {
				return fmt.Errorf("create table %s: %w", full, err)
			}
			continue
		}
		type colInfo struct {
			Name     string `db:"COLUMN_NAME"`
			Type     string `db:"COLUMN_TYPE"`
			Nullable string `db:"IS_NULLABLE"`
		}
		var have []colInfo
		if err := d.X.Select(&have, "SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?", full); err != nil {
			return err
		}
		haveMap := map[string]colInfo{}
		for _, h := range have {
			haveMap[strings.ToLower(h.Name)] = h
		}
		var add, modify []string
		for _, col := range t.columns {
			h, ok := haveMap[col.name]
			if !ok {
				add = append(add, "ADD COLUMN "+col.mysqlDef())
				continue
			}
			if normalizeType(h.Type) != normalizeType(col.typ) || (h.Nullable == "NO") != col.notNull {
				if col.auto {
					// Never rewrite an auto-increment key; a type difference there is harmless
					continue
				}
				modify = append(modify, "MODIFY COLUMN "+col.mysqlDef())
			}
		}
		if len(add)+len(modify) > 0 {
			if _, err := d.X.Exec("ALTER TABLE `" + full + "` " + strings.Join(append(add, modify...), ", ")); err != nil {
				return fmt.Errorf("update table %s: %w", full, err)
			}
		}
	}
	return nil
}

func (d *DB) migrateSQLite() error {
	for _, t := range schema {
		full := TablePrefix + t.name
		var defs []string
		for _, col := range t.columns {
			if col.auto {
				defs = append(defs, "`"+col.name+"` INTEGER PRIMARY KEY AUTOINCREMENT")
				continue
			}
			def := "`" + col.name + "` " + col.sqliteType()
			if col.notNull {
				def += " NOT NULL"
			}
			if col.name == t.pk {
				def += " PRIMARY KEY"
			}
			defs = append(defs, def)
		}
		if _, err := d.X.Exec("CREATE TABLE IF NOT EXISTS `" + full + "` (" + strings.Join(defs, ",") + ")"); err != nil {
			return fmt.Errorf("create table %s: %w", full, err)
		}
		var have []struct {
			Cid     int     `db:"cid"`
			Name    string  `db:"name"`
			Type    string  `db:"type"`
			NotNull int     `db:"notnull"`
			Dflt    *string `db:"dflt_value"`
			PK      int     `db:"pk"`
		}
		if err := d.X.Select(&have, "PRAGMA table_info(`"+full+"`)"); err != nil {
			return err
		}
		haveMap := map[string]bool{}
		for _, h := range have {
			haveMap[strings.ToLower(h.Name)] = true
		}
		for _, col := range t.columns {
			if haveMap[col.name] {
				continue
			}
			// SQLite can't add a NOT NULL column without a default, so new columns are nullable there
			if _, err := d.X.Exec("ALTER TABLE `" + full + "` ADD COLUMN `" + col.name + "` " + col.sqliteType()); err != nil {
				return fmt.Errorf("update table %s: %w", full, err)
			}
		}
	}
	return nil
}
