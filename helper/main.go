// beeper-media-helper unlocks files that Beeper Desktop 4.3.113 can't read.
//
//	beeper-media-helper check          Is account.db damaged? Works on a temporary copy.
//	beeper-media-helper watch          Unlock new stickers/media while Beeper is open.
//
// It opens Beeper's databases read-only. It reads the file keys from index.db and the login
// from account.db, sends the login only to Beeper's own server (https, *.beeper.com), and
// writes only missing files in Beeper's media folder. It never logs keys, logins or messages.
package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"maunium.net/go/mautrix/crypto/attachment"
	_ "modernc.org/sqlite"
)

const maxSize = 100 << 20

var (
	mediaRef = regexp.MustCompile(`mxc://([A-Za-z0-9.:-]+)/([A-Za-z0-9._~=-]+)\?encryptedFileInfoJSON=([A-Za-z0-9_-]+)`)
	errLogin = errors.New("Beeper's server did not accept the login")
)

type helper struct {
	data   string
	client *http.Client
	base   string
	token  string
	tries  map[string]int
	next   map[string]time.Time
	seen   map[string]bool
	log    func(string, ...any)
}

func openRO(path string) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(3000)&_pragma=query_only(1)"}
	db, err := sql.Open("sqlite", u.String())
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

// Only ever talk to Beeper, and only over https.
func checkServer(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || !(u.Hostname() == "beeper.com" || strings.HasSuffix(u.Hostname(), ".beeper.com")) {
		return "", errors.New("the saved server is not a Beeper address")
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/"), nil
}

func (h *helper) login() error {
	db, err := openRO(filepath.Join(h.data, "account.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	var server, token string
	if err = db.QueryRow("SELECT homeserver, access_token FROM account LIMIT 1").Scan(&server, &token); err != nil {
		return fmt.Errorf("could not read Beeper's login: %w", err)
	}
	h.base, err = checkServer(server)
	h.token = token
	return err
}

func (h *helper) fetch(host, id string, info *attachment.EncryptedFile) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", h.base+"/_matrix/client/v1/media/download/"+url.PathEscape(host)+"/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := h.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // the full error holds the file's address
			err = ue.Err
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 {
		return nil, errLogin
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxSize {
		return nil, errors.New("file is over 100 MB")
	}
	if err = info.PrepareForDecryption(); err != nil {
		return nil, err
	}
	return info.Decrypt(body)
}

func save(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".monterey-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	// Link instead of rename: it never replaces a file Beeper already has.
	if err = os.Link(f.Name(), path); errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

// One look at the newest messages, trying at most max files (0: no limit).
// Returns how many files were tried and how many were unlocked.
func (h *helper) scan(db *sql.DB, limit, max int) (tried, done int, err error) {
	rows, err := db.Query("SELECT message FROM (SELECT message FROM mx_room_messages ORDER BY rowid DESC LIMIT ?) WHERE instr(message, 'encryptedFileInfoJSON=') > 0", limit)
	if err != nil {
		return 0, 0, err
	}
	var refs [][]string
	for rows.Next() {
		var m string
		if err = rows.Scan(&m); err != nil {
			break
		}
		refs = append(refs, mediaRef.FindAllStringSubmatch(m, -1)...)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return 0, 0, err
	}
	for _, r := range refs {
		host, id, key := r[1], r[2], r[1]+"/"+r[2]
		if h.seen[key] || time.Now().Before(h.next[key]) {
			continue
		}
		raw, err := base64.RawURLEncoding.DecodeString(r[3])
		var info attachment.EncryptedFile
		if err != nil || json.Unmarshal(raw, &info) != nil {
			h.seen[key] = true
			continue
		}
		if info.Version == attachment.VersionAES256CTR { // Beeper reads these itself
			h.seen[key] = true
			continue
		}
		if info.Version != attachment.VersionBeeperFLOE {
			h.seen[key] = true
			h.log("A file uses an unknown format: %.40q", info.Version)
			continue
		}
		path := filepath.Join(h.data, "media", host, id)
		if strings.Trim(host, ".") == "" || strings.Trim(id, ".") == "" {
			h.seen[key] = true
			continue
		}
		if _, err = os.Stat(path); err == nil {
			h.seen[key] = true
			continue
		}
		if max > 0 && tried == max {
			break
		}
		tried++
		body, err := h.fetch(host, id, &info)
		if errors.Is(err, errLogin) {
			if lerr := h.login(); lerr != nil {
				return tried, done, lerr
			}
		}
		if err == nil {
			err = save(path, body)
		}
		if err != nil {
			h.tries[key]++
			h.log("Could not unlock a file (try %d): %v", h.tries[key], err)
			h.next[key] = time.Now().Add(time.Duration(1<<h.tries[key]) * time.Second)
			h.seen[key] = h.tries[key] >= 6
			continue
		}
		h.seen[key] = true
		done++
		h.log("Unlocked a file (%d KB)", (len(body)+1023)/1024)
	}
	return tried, done, nil
}

func newHelper(data string, log func(string, ...any)) *helper {
	return &helper{data: data, client: &http.Client{}, tries: map[string]int{}, next: map[string]time.Time{}, seen: map[string]bool{}, log: log}
}

func beeperOpen() bool {
	return exec.Command("/usr/bin/pgrep", "-f", "Beeper Desktop.app/Contents/MacOS/Beeper Desktop").Run() == nil
}

// Kept for as long as the program runs. A local variable would be cleaned up, which drops the lock.
var lockFile *os.File

func takeLock(path string, wait time.Duration) (bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	for end := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			lockFile = f
			return true, nil
		}
		if time.Now().After(end) {
			f.Close()
			return false, nil
		}
	}
}

// New messages first. Older files are done two at a time in between, so they never hold up a new sticker.
func (h *helper) pass(db *sql.DB, backlog *bool) error {
	if _, _, err := h.scan(db, 300, 3); err != nil || !*backlog {
		return err
	}
	tried, _, err := h.scan(db, 20000, 2)
	if err == nil && tried == 0 {
		*backlog = false
		h.log("Older files are done")
	}
	return err
}

func watch(data string) error {
	log := func(f string, a ...any) { fmt.Println(time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(f, a...)) }
	ok, err := takeLock(filepath.Join(os.TempDir(), "beeper-media-helper.lock"), 5*time.Second)
	if err != nil || !ok {
		return err // not ok: already running
	}
	for i := 0; !beeperOpen(); i++ {
		if i > 60 {
			return errors.New("Beeper did not open")
		}
		time.Sleep(time.Second)
	}
	h := newHelper(data, log)
	for i := 0; ; i++ {
		if err = h.login(); err == nil {
			break
		} else if i == 10 {
			return err
		}
		time.Sleep(3 * time.Second)
	}
	db, err := openRO(filepath.Join(data, "index.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	log("Started")
	backlog, last := true, ""
	for checked := time.Now(); ; {
		busy := backlog
		if err = h.pass(db, &backlog); err == nil {
			last = ""
		} else if busy = false; err.Error() != last {
			last = err.Error()
			log("Could not look for new files: %v", err)
		}
		if time.Since(checked) > 5*time.Second {
			if !beeperOpen() {
				log("Beeper closed")
				return nil
			}
			checked = time.Now()
		}
		if busy {
			time.Sleep(200 * time.Millisecond)
		} else {
			time.Sleep(time.Second)
		}
	}
}

// Prints OK, DAMAGED or MISSING.
func check(data string) (string, error) {
	src := filepath.Join(data, "account.db")
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return "MISSING", nil
	}
	tmp, err := os.MkdirTemp("", "beeper-check-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp) // our own temporary copy: it holds private keys
	for _, x := range []string{"", "-wal"} {
		in, err := os.Open(src + x)
		if x != "" && errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", err
		}
		out, err := os.OpenFile(filepath.Join(tmp, "account.db"+x), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err == nil {
			_, err = io.Copy(out, in)
			if cerr := out.Close(); err == nil {
				err = cerr
			}
		}
		in.Close()
		if err != nil {
			return "", err
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(tmp, "account.db"))
	if err != nil {
		return "", err
	}
	defer db.Close()
	var res string
	if err = db.QueryRow("PRAGMA integrity_check(1)").Scan(&res); err != nil {
		if strings.Contains(err.Error(), "malformed") || strings.Contains(err.Error(), "not a database") {
			return "DAMAGED", nil
		}
		return "", err
	}
	if res != "ok" {
		return "DAMAGED", nil
	}
	return "OK", nil
}

func main() {
	home, err := os.UserHomeDir()
	data := filepath.Join(home, "Library", "Application Support", "BeeperTexts")
	mode := ""
	if len(os.Args) == 2 {
		mode = os.Args[1]
	}
	switch {
	case err != nil:
	case mode == "check":
		var r string
		if r, err = check(data); err == nil {
			fmt.Println(r)
		}
	case mode == "watch":
		err = watch(data)
	default:
		err = errors.New("usage: beeper-media-helper check | watch")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "STOPPED:", err)
		os.Exit(1)
	}
}
