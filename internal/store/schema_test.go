package store

import (
	"strings"
	"testing"
)

func TestNormalizeType(t *testing.T) {
	tests := []struct{ in, want string }{
		{"int(11)", "int"},
		{"INT(11)", "int"},
		{" bigint(20) ", "bigint"},
		{"smallint(6)", "smallint"},
		{"mediumint(9)", "mediumint"},
		{"int", "int"},
		{"tinyint(1)", "tinyint(1)"}, // tinyint(1) is the boolean type: its width matters
		{"varchar(8)", "varchar(8)"},
		{"VARCHAR(255)", "varchar(255)"},
		{"int(10) unsigned", "int unsigned"},
		{"enum('A','B')", "enum('a','b')"},
		{"timestamp", "timestamp"},
		{"longtext", "longtext"},
	}
	for _, tt := range tests {
		if got := normalizeType(tt.in); got != tt.want {
			t.Errorf("normalizeType(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	// Every schema type compares equal to itself after normalising, and to the MySQL 5.7 spelling with a width
	for _, tb := range schema {
		for _, col := range tb.columns {
			if normalizeType(col.typ) != normalizeType(strings.ToUpper(col.typ)) {
				t.Errorf("%s.%s: type %q not case-insensitive", tb.name, col.name, col.typ)
			}
			if col.typ == "int" && normalizeType("int(11)") != normalizeType(col.typ) {
				t.Errorf("%s.%s: int(11) and int differ", tb.name, col.name)
			}
		}
	}
}

func TestMySQLDef(t *testing.T) {
	tests := []struct {
		col  column
		want string
	}{
		{c("key", "varchar(8)"), "`key` VARCHAR(8) NULL"},
		{c("content", "longtext"), "`content` LONGTEXT NULL"},
		{nn("created_at", "timestamp"), "`created_at` TIMESTAMP NOT NULL"},
		{autoID("id"), "`id` INT NOT NULL AUTO_INCREMENT"},
		{c("type", "enum('PASTE','MULTI_PASTE','FILE')"), "`type` ENUM('PASTE','MULTI_PASTE','FILE') NULL"},
		{c("remember", "tinyint(1)"), "`remember` TINYINT(1) NULL"},
	}
	for _, tt := range tests {
		if got := tt.col.mysqlDef(); got != tt.want {
			t.Errorf("mysqlDef(%+v) = %q, want %q", tt.col, got, tt.want)
		}
	}
}

func TestSQLiteType(t *testing.T) {
	tests := []struct{ typ, want string }{
		{"int", "INTEGER"},
		{"tinyint(1)", "INTEGER"},
		{"bigint", "INTEGER"},
		{"timestamp", "DATETIME"},
		{"varchar(8)", "TEXT"},
		{"text", "TEXT"},
		{"longtext", "TEXT"},
		{"enum('A')", "TEXT"},
	}
	for _, tt := range tests {
		if got := c("x", tt.typ).sqliteType(); got != tt.want {
			t.Errorf("sqliteType(%q) = %q, want %q", tt.typ, got, tt.want)
		}
	}
}

func TestSchemaIsConsistent(t *testing.T) {
	seen := map[string]bool{}
	for _, tb := range schema {
		if seen[tb.name] {
			t.Errorf("table %s listed twice", tb.name)
		}
		seen[tb.name] = true
		cols := map[string]bool{}
		pkFound := false
		for _, col := range tb.columns {
			if cols[col.name] {
				t.Errorf("%s.%s listed twice", tb.name, col.name)
			}
			cols[col.name] = true
			if col.name == tb.pk {
				pkFound = true
			}
			if col.auto && col.name != tb.pk {
				t.Errorf("%s.%s is auto-increment but not the primary key", tb.name, col.name)
			}
		}
		if !pkFound {
			t.Errorf("%s: primary key %q isn't a column", tb.name, tb.pk)
		}
	}
}

type sqliteCol struct {
	Cid     int     `db:"cid"`
	Name    string  `db:"name"`
	Type    string  `db:"type"`
	NotNull int     `db:"notnull"`
	Dflt    *string `db:"dflt_value"`
	PK      int     `db:"pk"`
}

func sqliteColumns(t *testing.T, db *DB, table string) map[string]sqliteCol {
	t.Helper()
	var cols []sqliteCol
	if err := db.X.Select(&cols, "PRAGMA table_info(`"+table+"`)"); err != nil {
		t.Fatal(err)
	}
	out := map[string]sqliteCol{}
	for _, c := range cols {
		out[c.Name] = c
	}
	return out
}

func sqliteTables(t *testing.T, db *DB) map[string]bool {
	t.Helper()
	var names []string
	if err := db.X.Select(&names, "SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'pastefy_%'"); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, n := range names {
		out[n] = true
	}
	return out
}

// checkSQLiteSchema verifies every table and column of the schema exists with the expected type and key.
func checkSQLiteSchema(t *testing.T, db *DB) {
	t.Helper()
	tables := sqliteTables(t, db)
	if len(tables) != len(schema) {
		t.Errorf("%d pastefy_ tables, want %d: %v", len(tables), len(schema), sortedKeys(tables))
	}
	for _, tb := range schema {
		full := TablePrefix + tb.name
		if !tables[full] {
			t.Errorf("table %s missing", full)
			continue
		}
		have := sqliteColumns(t, db, full)
		if len(have) != len(tb.columns) {
			t.Errorf("%s has %d columns, want %d", full, len(have), len(tb.columns))
		}
		for _, col := range tb.columns {
			h, ok := have[col.name]
			if !ok {
				t.Errorf("%s.%s missing", full, col.name)
				continue
			}
			if h.Type != col.sqliteType() {
				t.Errorf("%s.%s type %s, want %s", full, col.name, h.Type, col.sqliteType())
			}
			if (h.PK > 0) != (col.name == tb.pk) {
				t.Errorf("%s.%s pk=%d, want primary key %s", full, col.name, h.PK, tb.pk)
			}
		}
	}
}

func TestMigrateSQLiteFresh(t *testing.T) {
	db := openSQLite(t)
	if err := db.Migrate(); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	checkSQLiteSchema(t, db)

	// Data survives a second run, which changes nothing
	if _, err := db.Exec("INSERT INTO `pastefy_tag_listing` (`tag`, `paste_count`) VALUES (?, ?)", "go", 3); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := db.Migrate(); err != nil {
			t.Fatalf("Migrate run %d: %v", i+2, err)
		}
	}
	checkSQLiteSchema(t, db)
	if n := db.Count("SELECT `paste_count` FROM `pastefy_tag_listing` WHERE `tag` = ?", "go"); n != 3 {
		t.Errorf("row after re-running Migrate: paste_count %d, want 3", n)
	}
}

func TestMigrateSQLiteAutoIncrementKeys(t *testing.T) {
	db := openSQLite(t)
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	var sqlText string
	if err := db.Get(&sqlText, "SELECT sql FROM sqlite_master WHERE name = 'pastefy_pastes'"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sqlText, "`id` INTEGER PRIMARY KEY AUTOINCREMENT") {
		t.Errorf("pastes table: %s", sqlText)
	}
	// AUTOINCREMENT never reuses an id, even after the newest row was deleted
	for i := 0; i < 2; i++ {
		db.Exec("INSERT INTO `pastefy_paste_tags` (`paste`, `tag`) VALUES ('p', 't')")
	}
	db.Exec("DELETE FROM `pastefy_paste_tags` WHERE `id` = 2")
	tag := &PasteTag{Paste: Ptr("p"), Tag: Ptr("t")}
	if err := db.Insert("paste_tags", tag); err != nil {
		t.Fatal(err)
	}
	if tag.ID != 3 {
		t.Errorf("new id %d after deleting id 2, want 3", tag.ID)
	}
	// NOT NULL columns are enforced on fresh tables
	if _, err := db.Exec("INSERT INTO `pastefy_tag_listing` (`tag`) VALUES (NULL)"); err == nil {
		t.Error("NULL accepted in tag_listing.tag (NOT NULL)")
	}
}

func TestMigrateSQLiteAddsMissingColumns(t *testing.T) {
	db := openSQLite(t)
	// An older database: users without time_zone and password_hash, pastes without hash and length
	for _, q := range []string{
		"CREATE TABLE `pastefy_users` (`id` TEXT NOT NULL PRIMARY KEY, `name` TEXT, `unique_name` TEXT, `email` TEXT, `avatar` TEXT, `auth_id` TEXT, `auth_provider` TEXT, `type` TEXT, `created_at` DATETIME NOT NULL, `updated_at` DATETIME NOT NULL)",
		"INSERT INTO `pastefy_users` (`id`, `name`, `type`, `created_at`, `updated_at`) VALUES ('abcd1234', 'old user', 'ADMIN', '2020-01-02 03:04:05+00:00', '2020-01-02 03:04:05+00:00')",
		"CREATE TABLE `pastefy_pastes` (`id` INTEGER PRIMARY KEY AUTOINCREMENT, `key` TEXT, `title` TEXT, `content` TEXT)",
		"INSERT INTO `pastefy_pastes` (`key`, `title`, `content`) VALUES ('oldpaste', 'Old', 'hello')",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	checkSQLiteSchema(t, db)

	s := New(db)
	u := s.UserByID("abcd1234")
	if u == nil {
		t.Fatal("existing user lost or unreadable after Migrate")
	}
	if Deref(u.Name) != "old user" || !u.IsAdmin() || u.TimeZone != nil || u.PasswordHash != nil {
		t.Errorf("migrated user = %+v", u)
	}
	u.TimeZone = Ptr("Europe/Berlin")
	if err := s.SaveUser(u); err != nil {
		t.Fatalf("writing the added column: %v", err)
	}
	if got := s.UserByID("abcd1234"); Deref(got.TimeZone) != "Europe/Berlin" {
		t.Errorf("time_zone after save = %v", got.TimeZone)
	}
	p := s.PasteByKey("oldpaste")
	if p == nil || s.Content(p, false) != "hello" || p.Hash != nil || p.Length != nil {
		t.Errorf("migrated paste = %+v", p)
	}
	// New nullable columns accept NULL (SQLite can't add NOT NULL columns without a default)
	if c := sqliteColumns(t, db, "pastefy_users")["time_zone"]; c.NotNull != 0 {
		t.Errorf("added column time_zone is NOT NULL")
	}
}

// ---- MariaDB/MySQL (PASTEFY_TEST_MYSQL) ----

type mysqlCol struct {
	Name     string `db:"COLUMN_NAME"`
	Type     string `db:"COLUMN_TYPE"`
	Nullable string `db:"IS_NULLABLE"`
	Extra    string `db:"EXTRA"`
	Key      string `db:"COLUMN_KEY"`
}

func mysqlColumns(t *testing.T, db *DB, table string) map[string]mysqlCol {
	t.Helper()
	var cols []mysqlCol
	if err := db.X.Select(&cols, "SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, EXTRA, COLUMN_KEY FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?", table); err != nil {
		t.Fatal(err)
	}
	out := map[string]mysqlCol{}
	for _, c := range cols {
		out[strings.ToLower(c.Name)] = c
	}
	return out
}

func checkMySQLSchema(t *testing.T, db *DB) {
	t.Helper()
	var names []string
	if err := db.X.Select(&names, "SELECT TABLE_NAME FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE()"); err != nil {
		t.Fatal(err)
	}
	if len(names) != len(schema) {
		t.Errorf("%d tables, want %d: %v", len(names), len(schema), names)
	}
	for _, tb := range schema {
		full := TablePrefix + tb.name
		have := mysqlColumns(t, db, full)
		if len(have) == 0 {
			t.Errorf("table %s missing", full)
			continue
		}
		if len(have) != len(tb.columns) {
			t.Errorf("%s has %d columns, want %d", full, len(have), len(tb.columns))
		}
		for _, col := range tb.columns {
			h, ok := have[col.name]
			if !ok {
				t.Errorf("%s.%s missing", full, col.name)
				continue
			}
			if normalizeType(h.Type) != normalizeType(col.typ) {
				t.Errorf("%s.%s type %s, want %s", full, col.name, h.Type, col.typ)
			}
			if (h.Nullable == "NO") != col.notNull {
				t.Errorf("%s.%s nullable %s, want notNull=%v", full, col.name, h.Nullable, col.notNull)
			}
			if strings.Contains(h.Extra, "auto_increment") != col.auto {
				t.Errorf("%s.%s extra %q, want auto=%v", full, col.name, h.Extra, col.auto)
			}
			if (h.Key == "PRI") != (col.name == tb.pk) {
				t.Errorf("%s.%s key %q, want primary key %s", full, col.name, h.Key, tb.pk)
			}
		}
	}
}

func TestMigrateMySQLFresh(t *testing.T) {
	db := openMySQL(t)
	if err := db.Migrate(); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	checkMySQLSchema(t, db)
	if _, err := db.Exec("INSERT INTO `pastefy_tag_listing` (`tag`, `paste_count`) VALUES (?, ?)", "go", 3); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	checkMySQLSchema(t, db)
	if n := db.Count("SELECT `paste_count` FROM `pastefy_tag_listing` WHERE `tag` = ?", "go"); n != 3 {
		t.Errorf("row after re-running Migrate: paste_count %d, want 3", n)
	}
	var charset string
	if err := db.Get(&charset, "SELECT CCSA.CHARACTER_SET_NAME FROM information_schema.TABLES T JOIN information_schema.COLLATION_CHARACTER_SET_APPLICABILITY CCSA ON CCSA.COLLATION_NAME = T.TABLE_COLLATION WHERE T.TABLE_SCHEMA = DATABASE() AND T.TABLE_NAME = 'pastefy_pastes'"); err != nil {
		t.Fatal(err)
	}
	if charset != "utf8mb4" {
		t.Errorf("pastes charset %s, want utf8mb4", charset)
	}
}

func TestMigrateMySQLRepairsColumns(t *testing.T) {
	db := openMySQL(t)
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO `pastefy_users` (`id`, `name`, `created_at`, `updated_at`) VALUES ('abcd1234', 'kept', NOW(), NOW())"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"ALTER TABLE `pastefy_users` DROP COLUMN `time_zone`",                            // missing column
		"ALTER TABLE `pastefy_users` MODIFY COLUMN `unique_name` VARCHAR(10) NULL",       // wrong type
		"ALTER TABLE `pastefy_users` MODIFY COLUMN `name` TEXT NOT NULL",                 // wrong nullability
		"ALTER TABLE `pastefy_pastes` MODIFY COLUMN `id` BIGINT NOT NULL AUTO_INCREMENT", // auto key: left alone
		"ALTER TABLE `pastefy_pastes` MODIFY COLUMN `version` INT(11) NULL",              // display width only
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.Migrate(); err != nil {
		t.Fatal(err)
	}
	users := mysqlColumns(t, db, "pastefy_users")
	if _, ok := users["time_zone"]; !ok {
		t.Error("time_zone not added back")
	}
	if users["unique_name"].Type != "varchar(33)" {
		t.Errorf("unique_name type %s, want varchar(33)", users["unique_name"].Type)
	}
	if users["name"].Nullable != "YES" {
		t.Errorf("name nullable %s, want YES", users["name"].Nullable)
	}
	if got := mysqlColumns(t, db, "pastefy_pastes")["id"].Type; !strings.HasPrefix(got, "bigint") {
		t.Errorf("auto-increment id rewritten to %s; it should be left alone", got)
	}
	var name string
	if err := db.Get(&name, "SELECT `name` FROM `pastefy_users` WHERE `id` = 'abcd1234'"); err != nil || name != "kept" {
		t.Errorf("existing row after repair: %q, %v", name, err)
	}
}
