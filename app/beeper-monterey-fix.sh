#!/bin/bash
# beeper-monterey-fix: get Beeper Desktop 4.3.113 working on an Intel Mac with macOS 12 (Monterey).
#
#   bash beeper-monterey-fix.sh install   Install the official, unmodified 4.3.113 app
#   bash beeper-monterey-fix.sh check     Look for database damage (changes nothing)
#   bash beeper-monterey-fix.sh repair    Repair a damaged encryption/sync database (account.db)
#   bash beeper-monterey-fix.sh block     Stop Beeper updating to builds that need macOS 13+ (asks for your password)
#   bash beeper-monterey-fix.sh unblock   Allow updates again (asks for your password)
#
# Unofficial. Not made or supported by Beeper or Automattic. Use at your own risk.
# It does not modify or re-sign the app, uses sudo only for block/unblock, deletes nothing, and sends no data anywhere.
# Backups go in your home folder. DATABASE BACKUPS CONTAIN YOUR PRIVATE KEYS: never share them.
set -u
MODE="${1:-}"
ID=com.automattic.beeper.desktop
TEAM=PZYM8XX95Q
URL="https://beeper-desktop.download.beeper.com/builds/Beeper-4.3.113-mac.zip"
SHA=ef7692df1ceaaf65263514fde1ecb2ea8f0a914825b39c2d1ab15af46868de6c
SCHEMA=48
APPS="${BEEPER_APPS_DIR:-/Applications}"
APP="$APPS/Beeper Desktop.app"
DATA="$HOME/Library/Application Support/BeeperTexts"
DB="$DATA/account.db"
SQ="${BEEPER_SQLITE:-}"
PAT="Beeper Desktop.app/Contents/MacOS/Beeper Desktop"
HOSTS="${BEEPER_HOSTS:-/etc/hosts}"
STAMP="$(date +%Y%m%d-%H%M%S)-$$"
R=/dev/null
say() { printf '%s\n' "$*"; }
die() { say "STOPPED: $*"; exit 1; }
running() { pgrep -f "$PAT" >/dev/null 2>&1; }
marked() { xattr -lr "$1" 2>/dev/null | grep -q com.apple.quarantine; }
blocked() { grep -Eq '^[^#]*beeper-desktop\.download\.beeper\.com' "$HOSTS" 2>/dev/null; }
q() { "$SQ" -batch -init /dev/null "$1" "$2" 2>/dev/null; }

close_beeper() {
  running || return 0
  say "Closing Beeper"
  osascript -e "tell application id \"$ID\" to quit" >/dev/null 2>&1 &
  n=0; while running && [ $n -lt 25 ]; do sleep 1; n=$((n+1)); done
  running && die "Beeper is still open. Quit it with Cmd+Q, then run this again."
  sleep 2
}

# Beeper's database needs SQLite 3.38+, macOS 12 has 3.37. Fetch the conda-forge
# build into the backup folder (nothing is installed) and check its fingerprint.
get_tool() {
  while read -r sum name; do
    f="$BACKUP/tool/$name"
    curl -fsSL --retry 3 --max-time 120 -o "$f" "https://conda.anaconda.org/conda-forge/osx-64/$name" || die "could not download $name. Check your internet connection and run this again."
    [ "$(shasum -a 256 "$f" | awk '{print $1}')" = "$sum" ] || die "$name failed its safety check."
    tar -xjf "$f" -C "$BACKUP/tool" || die "could not unpack $name."
  done <<'LIST'
6dac7b1a5b2111a0781735050b3cf8dd1dbbf0253b0bd857863c1d9e6e26beab sqlite-3.40.0-h9ae0607_0.tar.bz2
c65dc1200a252832db49bdd6836c512a0eaafe97aa914b9f8358b15eebb1d94b readline-8.1.2-h3899abd_0.tar.bz2
9794a23d03586c99cac49d4ae3d5337faaa6bfc256b31d2662ff4ad5972be143 ncurses-6.3-h96cf925_1.tar.bz2
0d954350222cc12666a1f4852dbc9bcf4904d8e467d29505f2b04ded6518f890 libzlib-1.2.13-hfd90126_4.tar.bz2
LIST
  # One library points at its builder's own folder, so tell macOS to look in ours.
  cat > "$BACKUP/tool/run-sqlite" <<'RUN'
#!/bin/bash
T="$(cd "$(dirname "$0")" && pwd)"
DYLD_FALLBACK_LIBRARY_PATH="$T/lib:/usr/lib" exec "$T/bin/sqlite3" "$@"
RUN
  chmod 700 "$BACKUP/tool/run-sqlite" || die "could not prepare the SQLite tool."
  SQ="$BACKUP/tool/run-sqlite"
}
healthy() { [ "$(q "$1" 'PRAGMA integrity_check(5);' | head -1)" = ok ]; }
tables() { q "$1" "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE 'lost_and_found%' ORDER BY name;"; }
objects() { q "$1" "SELECT type||' '||name FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' AND name NOT LIKE 'lost_and_found%' ORDER BY 1;"; }
count() { q "$1" "SELECT count(*) FROM \"$2\" NOT INDEXED;"; }

# Is the repaired database ($1) safe to use in place of the damaged one ($2)?
acceptable() {
  healthy "$1" || { say "   Check failed: still damaged"; return 1; }
  if [ -z "$(objects "$2")" ] || [ "$(objects "$1")" != "$(objects "$2")" ]; then
    say "   Check failed: structure differs"
    { objects "$2" | sed 's/^/missing: /'; objects "$1" | sed 's/^/missing: /'; } | sort | uniq -u | head -20 >> "$R"; return 1
  fi
  for t in version mx_version crypto_version crypto_account account; do
    tables "$2" | grep -qx "$t" || continue
    a="$("$SQ" -batch -init /dev/null "$2" ".mode quote" "SELECT * FROM \"$t\" NOT INDEXED ORDER BY 1;" 2>/dev/null)" || { say "   Check failed: $t is unreadable"; return 1; }
    b="$("$SQ" -batch -init /dev/null "$1" ".mode quote" "SELECT * FROM \"$t\" NOT INDEXED ORDER BY 1;" 2>/dev/null)"
    [ "$a" = "$b" ] || { say "   Check failed: $t differs"; return 1; }
  done
  [ "$(count "$1" crypto_account)" -ge 1 ] 2>/dev/null || { say "   Check failed: no encryption account"; return 1; }
  for t in crypto_olm_session crypto_megolm_inbound_session; do
    a="$(count "$2" "$t")"; b="$(count "$1" "$t")"
    [ -n "$b" ] || { say "   Check failed: $t missing"; return 1; }
    if [ -z "$a" ] && { [ "$b" -eq 0 ] || [ "$LOST" -gt 0 ]; }; then say "   Check failed: $t may have lost keys ($b recovered)"; return 1; fi
    if [ -n "$a" ] && [ $((b * 100)) -lt $((a * 95)) ]; then say "   Check failed: too many rows lost from $t ($a -> $b)"; return 1; fi
  done
  return 0
}


LOST=0

do_install() {
  BACKUP="$HOME/Beeper-app-backup-$STAMP"
  mkdir -p "$BACKUP/unpack" || exit 1
  # A newer Beeper may already have upgraded the data to a format 4.3.113 can't read.
  if [ -f "$DATA/index.db" ]; then
    V="$(od -An -tu1 -j60 -N4 "$DATA/index.db" | awk '{print $1*16777216+$2*65536+$3*256+$4}')"
    [ "$V" -le "$SCHEMA" ] || die "your data was upgraded by a newer Beeper (format $V, this version reads $SCHEMA). Nothing was changed."
  fi
  # The full DMG has the app next to this script. Otherwise use the zip, or download it.
  SRC="$(cd "$(dirname "$0")" && pwd)/Beeper Desktop.app"
  ZIP=""
  for z in "$(cd "$(dirname "$0")" && pwd)/Beeper-4.3.113-mac.zip" "$HOME/Downloads/Beeper-4.3.113-mac.zip"; do
    [ -f "$z" ] && ZIP="$z" && break
  done
  if [ ! -d "$SRC" ] && [ -z "$ZIP" ]; then
    blocked && die "your hosts file blocks Beeper's download server, so the app can't be downloaded. Run unblock, then install, then block."
    say "Downloading 4.3.113 from Beeper (240 MB)"
    ZIP="$BACKUP/Beeper-4.3.113-mac.zip"
    curl -fL --retry 3 -o "$ZIP" "$URL" || die "the download failed."
  fi
  say "Checking the app"
  NEW="$BACKUP/unpack/Beeper Desktop.app"
  if [ -d "$SRC" ]; then
    ditto "$SRC" "$NEW" || die "could not copy the app."
    grep -A1 '<key>CFBundleShortVersionString</key>' "$NEW/Contents/Info.plist" | grep -q '<string>4\.3\.113</string>' || die "the app next to this script is not version 4.3.113."
  else
    [ "$(shasum -a 256 "$ZIP" | awk '{print $1}')" = "$SHA" ] || die "the zip is incomplete or altered: $ZIP"
    ditto -x -k "$ZIP" "$BACKUP/unpack" || die "could not unpack the app."
  fi
  codesign --verify --deep --strict "$NEW" 2>/dev/null || die "Beeper's signature did not verify."
  codesign -dv "$NEW" 2>&1 | grep -q "^TeamIdentifier=$TEAM$" || die "the app is not signed by Beeper."
  spctl -a "$NEW" 2>/dev/null || die "macOS did not accept the app."
  # Only after those checks: clear the download mark. With it, macOS can run a temporary copy,
  # and Beeper's own "Move to Applications folder?" step can then delete the installed app.
  xattr -dr com.apple.quarantine "$NEW" 2>/dev/null
  marked "$NEW" && die "could not clear the download mark."
  close_beeper
  if [ -d "$APP" ]; then
    chflags -R nouchg "$APP" 2>/dev/null
    mv "$APP" "$BACKUP/old-app" || die "could not move the old app."
  fi
  mv "$NEW" "$APP" || die "could not install to $APPS. The app is in $BACKUP/unpack"
  codesign --verify --deep --strict "$APP" 2>/dev/null || die "the installed copy did not verify."
  say "Installed Beeper 4.3.113. Any previous copy is in $BACKUP"
  blocked || say "NEXT: block updates, or Beeper may replace this version."
  open "$APP"
}

prepare() {
  [ -f "$DB" ] || die "no Beeper database was found."
  BACKUP="$HOME/Beeper-database-backup-$STAMP"
  mkdir -m 700 "$BACKUP" && mkdir "$BACKUP/original" "$BACKUP/work" "$BACKUP/tool" || exit 1
  say "Getting a newer SQLite tool (about 3 MB, not installed)"
  [ -n "$SQ" ] || get_tool
  [ "$("$SQ" -batch -init /dev/null :memory: "SELECT '{\"a\":1}'->>'a';")" = 1 ] || die "the SQLite tool does not work on this Mac."
  close_beeper
  lsof -- "$DB" >/dev/null 2>&1 && die "another program is using Beeper's database. Restart your Mac and run this again."
  NEED=$(( $(du -k "$DB" | cut -f1) * 5 + 500000 ))
  [ "$(df -k "$HOME" | tail -1 | awk '{print $4}')" -gt "$NEED" ] || die "not enough free disk space (needs $((NEED / 1048576 + 1)) GB)."
  say "Backing up the database"
  for x in "" -wal -shm; do
    [ -f "$DB$x" ] || continue
    cp -p "$DB$x" "$BACKUP/original/" && cmp -s "$DB$x" "$BACKUP/original/account.db$x" || die "the backup copy failed."
  done
  cp -p "$BACKUP/original/account.db"* "$BACKUP/work/" || die "could not make a working copy."
  W="$BACKUP/work/account.db"
  q "$W" 'PRAGMA wal_checkpoint(TRUNCATE);' >/dev/null
  E="$("$SQ" -batch -init /dev/null "$W" 'SELECT count(*) FROM sqlite_master;' 2>&1)"
  case "$E" in ''|*[!0-9]*) die "the database can't be read at all: $E" ;; esac
  say "Checking for damage"
}

do_check() {
  prepare
  if healthy "$W"; then say "Result: NOT damaged. A repair won't help."
  else say "Result: DAMAGED. Run this script again with: repair"; fi
  say "Your data was not changed. You can open Beeper again. Private backup: $BACKUP"
}

do_repair() {
  prepare
  if healthy "$W"; then say "Your database is not damaged, so nothing was changed."; open "$APP"; return; fi
  GOOD=""
  say "   Damage confirmed. Method A: rebuilding indexes"
  cp "$W" "$BACKUP/work/a.db"
  q "$BACKUP/work/a.db" 'REINDEX;' >/dev/null
  acceptable "$BACKUP/work/a.db" "$W" && GOOD="$BACKUP/work/a.db"
  if [ -z "$GOOD" ]; then
    say "   Method B: recovering every readable record"
    "$SQ" -batch -init /dev/null "$W" .recover 2>/dev/null > "$BACKUP/work/b.sql"
    "$SQ" -batch -init /dev/null "$BACKUP/work/b.db" < "$BACKUP/work/b.sql" >/dev/null 2>&1
    for t in $(q "$BACKUP/work/b.db" "SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'lost_and_found%';"); do
      n="$(count "$BACKUP/work/b.db" "$t")"; LOST=$((LOST + ${n:-0}))
      say "   Unidentified records set aside: ${n:-0}"
      { echo "--- unidentified (page|columns|rows)"; q "$BACKUP/work/b.db" "SELECT rootpgno, nfield, count(*) FROM \"$t\" GROUP BY 1,2 ORDER BY 3 DESC LIMIT 20;"; } >> "$R"
      q "$BACKUP/work/b.db" "DROP TABLE \"$t\";"
    done
    acceptable "$BACKUP/work/b.db" "$W" && GOOD="$BACKUP/work/b.db"
  fi
  if [ -z "$GOOD" ]; then
    say "   Method C: exporting table by table"
    LOST=$((LOST + 1)) # an export can't show what it missed, so never trust it with unreadable key tables
    "$SQ" -batch -init /dev/null "$W" .dump 2>/dev/null | sed 's/^ROLLBACK;.*/COMMIT;/' > "$BACKUP/work/c.sql"
    "$SQ" -batch -init /dev/null "$BACKUP/work/c.db" < "$BACKUP/work/c.sql" >/dev/null 2>&1
    q "$BACKUP/work/c.db" "PRAGMA user_version=$(q "$W" 'PRAGMA user_version;');"
    acceptable "$BACKUP/work/c.db" "$W" && GOOD="$BACKUP/work/c.db"
  fi
  [ -n "$GOOD" ] || die "no repair passed the safety checks, so NOTHING was changed."
  say "   Repaired copy passed all checks. Rows (damaged -> repaired):"
  tables "$W" | while read -r t; do a="$(count "$W" "$t")"; b="$(count "$GOOD" "$t")"
    [ "$a" = "$b" ] || echo "      $t: ${a:-unreadable} -> $b"; done
  q "$GOOD" 'PRAGMA journal_mode=DELETE;' >/dev/null
  cp "$GOOD" "$DB.repaired" && cmp -s "$GOOD" "$DB.repaired" || die "could not write the repaired database. The original is still in place."
  chmod 600 "$DB.repaired"
  mkdir "$BACKUP/replaced"
  for x in -wal -shm ""; do
    [ -f "$DB$x" ] || continue
    mv "$DB$x" "$BACKUP/replaced/" || die "could not move account.db$x. Copies are in $BACKUP/original"
  done
  mv "$DB.repaired" "$DB" || die "could not finish the swap. Put back the files from $BACKUP/original"
  say "Repaired. The original is in $BACKUP (private: contains your keys)"
  say "Opening Beeper. Leave it open for a while so it can catch up."
  open "$APP"
}

do_block() {
  if blocked; then say "Updates are already blocked."; return; fi
  say "This adds one line to $HOSTS. Your Mac will ask for your password:"
  say "   0.0.0.0 beeper-desktop.download.beeper.com"
  printf '\n0.0.0.0 beeper-desktop.download.beeper.com\n' | sudo tee -a "$HOSTS" >/dev/null
  blocked || die "the line was not added."
  say "Updates are blocked. Beeper will show \"Update failed\", which is expected."
}

do_unblock() {
  if ! blocked; then say "Updates are not blocked."; return; fi
  say "This removes Beeper's line from $HOSTS and keeps a copy of the old file. Your Mac will ask for your password."
  sudo sed -i.beeper-backup '/^0\.0\.0\.0[[:space:]]*beeper-desktop\.download\.beeper\.com[[:space:]]*$/d' "$HOSTS"
  blocked && die "a different line in $HOSTS still blocks Beeper. Remove it by hand."
  say "Updates are allowed again."
}

case "$MODE" in install|check|repair|block|unblock) ;; *) say "Usage: bash $(basename "$0") install | check | repair | block | unblock"; exit 2 ;; esac
[ "$(uname -s)" = Darwin ] || die "this is for macOS only."
[ "$(uname -m)" = x86_64 ] || die "this is for Intel Macs only."
case "$(sw_vers -productVersion)" in 12.*) ;; *) die "this is for macOS 12 (Monterey) only." ;; esac
"do_$MODE"
