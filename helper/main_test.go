package main

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"maunium.net/go/mautrix/crypto/attachment"
)

func TestUnlock(t *testing.T) {
	data := t.TempDir()
	files := map[string][]byte{}
	var hits, auth int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("Authorization") != "Bearer good" {
			auth++
			w.WriteHeader(401)
			return
		}
		b, ok := files[strings.TrimPrefix(r.URL.Path, "/_hungryserv/u/_matrix/client/v1/media/download/")]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Write(b)
	}))
	defer srv.Close()
	// The app keeps index.db open in WAL mode while we read it.
	db, _ := sql.Open("sqlite", filepath.Join(data, "index.db")+"?_pragma=journal_mode(wal)")
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("CREATE TABLE mx_room_messages (id INTEGER PRIMARY KEY, message TEXT)"); err != nil {
		t.Fatal(err)
	}
	add := func(id string, info any) {
		j, _ := json.Marshal(info)
		m, _ := json.Marshal(map[string]any{"attachments": []any{map[string]any{"id": "mxc://local.beeper.com/" + id, "isSticker": true, "srcURL": "mxc://local.beeper.com/" + id + "?encryptedFileInfoJSON=" + base64.RawURLEncoding.EncodeToString(j)}}})
		if _, err := db.Exec("INSERT INTO mx_room_messages (message) VALUES (?)", string(m)); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string][]byte{}
	put := func(id string, n int) {
		plain := bytes.Repeat([]byte("RIFFwebp"), n/8+1)[:n]
		ff := attachment.NewFLOEFile()
		enc, err := ff.Encrypt(plain)
		if err != nil {
			t.Fatal(err)
		}
		files["local.beeper.com/"+id], want[id] = enc, plain
		add(id, ff)
	}
	for _, n := range []int{1, 4063, 4064, 4065, 70000} { // around the 4 KB chunk edges
		put(fmt.Sprintf("s%d", n), n)
	}
	put("tampered", 9000)
	files["local.beeper.com/tampered"][5000] ^= 1
	put("cut", 9000)
	files["local.beeper.com/cut"] = files["local.beeper.com/cut"][:4096]
	put("gone", 10)
	delete(files, "local.beeper.com/gone")
	put("..", 10)
	put("have", 10)
	os.MkdirAll(filepath.Join(data, "media", "local.beeper.com"), 0o700)
	os.WriteFile(filepath.Join(data, "media", "local.beeper.com", "have"), []byte("beeper's own"), 0o600)
	add("old", attachment.NewEncryptedFile())
	add("odd", map[string]string{"v": "v9"})

	adb, _ := sql.Open("sqlite", filepath.Join(data, "account.db"))
	adb.Exec("CREATE TABLE account (user_id TEXT, device_id TEXT, access_token TEXT, homeserver TEXT)")
	adb.Exec("INSERT INTO account VALUES ('u','d','good','https://matrix.beeper.com/_hungryserv/u')")
	adb.Close()

	var log strings.Builder
	h := newHelper(data, func(f string, a ...any) { fmt.Fprintf(&log, f+"\n", a...) })
	if err := h.login(); err != nil || h.token != "good" || h.base != "https://matrix.beeper.com/_hungryserv/u" {
		t.Fatal(err, h.base)
	}
	h.client = srv.Client()
	h.base = srv.URL + "/_hungryserv/u"
	ro, _ := openRO(filepath.Join(data, "index.db"))
	defer ro.Close()
	_, n, err := h.scan(ro, 20000, 0)
	if err != nil || n != 5 {
		t.Fatal(n, err, log.String())
	}
	for id, plain := range want {
		got, err := os.ReadFile(filepath.Join(data, "media", "local.beeper.com", id))
		switch id {
		case "tampered", "cut", "gone", "..":
			if err == nil {
				t.Fatal("wrote a bad file:", id)
			}
		case "have":
			if string(got) != "beeper's own" {
				t.Fatal("replaced an existing file")
			}
		default:
			if !bytes.Equal(got, plain) {
				t.Fatal("wrong content:", id, err)
			}
		}
	}
	before := hits
	put("late", 500) // a sticker sent while the helper is running
	if _, n, err = h.scan(ro, 300, 0); err != nil || n != 1 || hits != before+1 {
		t.Fatal(n, err, hits-before)
	}
	// 400 newer text messages push old stickers out of the newest 300. A new sticker must still go first.
	for i := 0; i < 20; i++ {
		put(fmt.Sprintf("back%d", i), 100)
	}
	for i := 0; i < 400; i++ {
		db.Exec("INSERT INTO mx_room_messages (message) VALUES ('{}')")
	}
	backlog := true
	if err = h.pass(ro, &backlog); err != nil || !backlog {
		t.Fatal(err)
	}
	put("urgent", 100)
	old := func() int {
		m, _ := filepath.Glob(filepath.Join(data, "media", "local.beeper.com", "back*"))
		return len(m)
	}
	b4 := old()
	if err = h.pass(ro, &backlog); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(data, "media", "local.beeper.com", "urgent")); err != nil || b4 > 2 || old() > 4 {
		t.Fatal("a new sticker waited behind old files", b4, old())
	}
	for i := 0; i < 60 && backlog; i++ {
		h.pass(ro, &backlog)
	}
	if backlog || old() != 20 {
		t.Fatal("older files were not finished", old())
	}
	left, _ := filepath.Glob(filepath.Join(data, "media", "local.beeper.com", ".monterey-*"))
	if len(left) != 0 {
		t.Fatal("left temporary files")
	}
	if strings.Contains(log.String(), "good") || strings.Contains(log.String(), "late") || strings.Contains(log.String(), "127.0.0.1") {
		t.Fatal("log leaks details:\n" + log.String())
	}
	if _, err := ro.Exec("DELETE FROM mx_room_messages"); err == nil {
		t.Fatal("index.db is writable")
	}
	t.Log("\n" + log.String())
}

func TestLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock")
	if ok, err := takeLock(p, 0); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for i := 0; i < 5; i++ { // cleanup must not drop the lock
		runtime.GC()
		time.Sleep(20 * time.Millisecond)
	}
	f, _ := os.OpenFile(p, os.O_RDWR, 0)
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
		t.Fatal("a second copy could start")
	}
}

func TestServer(t *testing.T) {
	for s, ok := range map[string]bool{"https://matrix.beeper.com": true, "https://matrix.beeper.com/_hungryserv/a/": true, "http://matrix.beeper.com": false, "https://evilbeeper.com": false, "https://beeper.com.evil.com": false, "https://x@matrix.beeper.com": false, "https://beeper.com@evil.com": false, "": false} {
		if _, err := checkServer(s); (err == nil) != ok {
			t.Error(s, err)
		}
	}
}

func TestCheck(t *testing.T) {
	d := t.TempDir()
	if r, _ := check(d); r != "MISSING" {
		t.Fatal(r)
	}
	p := filepath.Join(d, "account.db")
	db, _ := sql.Open("sqlite", p)
	db.Exec("CREATE TABLE decryption(id INTEGER PRIMARY KEY, content TEXT)")
	db.Exec("CREATE INDEX i ON decryption(content->>'session_id')")
	for i := 0; i < 3000; i++ {
		db.Exec("INSERT INTO decryption(content) VALUES (?)", fmt.Sprintf(`{"session_id":"s%d"}`, i))
	}
	db.Close()
	if r, err := check(d); r != "OK" {
		t.Fatal(r, err)
	}
	b, _ := os.ReadFile(p)
	copy(b[len(b)/2:], bytes.Repeat([]byte{0xAA}, 8192))
	os.WriteFile(p, b, 0o600)
	if r, err := check(d); r != "DAMAGED" {
		t.Fatal(r, err)
	}
	if now, _ := os.ReadFile(p); !bytes.Equal(now, b) {
		t.Fatal("check changed the database")
	}
}
