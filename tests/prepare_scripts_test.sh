#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

pass=0
fail=0

assert_eq() {
  local desc="$1" expected="$2" actual="$3"
  if [[ "$expected" == "$actual" ]]; then
    echo "PASS: $desc"
    pass=$((pass + 1))
  else
    echo "FAIL: $desc (expected: '$expected', actual: '$actual')" >&2
    fail=$((fail + 1))
  fi
}

assert_grep() {
  local desc="$1" pattern="$2" file="$3"
  if grep -qE "$pattern" "$file"; then
    echo "PASS: $desc"
    pass=$((pass + 1))
  else
    echo "FAIL: $desc (pattern '$pattern' not found in $file)" >&2
    cat "$file" >&2
    fail=$((fail + 1))
  fi
}

# --- Test 1: prepare-env.sh with .env missing trailing newline ---
t1="$TMP_DIR/env-no-nl"
mkdir -p "$t1"
printf 'EXISTING_KEY=hello' > "$t1/.env"
(cd "$t1" && "$REPO_ROOT/prepare-env.sh" >/dev/null)
assert_grep "prepare-env preserves EXISTING_KEY on its own line" '^EXISTING_KEY=hello$' "$t1/.env"
assert_grep "prepare-env writes GOCLAW_ENCRYPTION_KEY on a new line" '^GOCLAW_ENCRYPTION_KEY=[0-9a-f]+$' "$t1/.env"
assert_grep "prepare-env writes GOCLAW_GATEWAY_TOKEN on a new line" '^GOCLAW_GATEWAY_TOKEN=[0-9a-f]+$' "$t1/.env"

# --- Test 2: prepare-env.sh with .env having trailing newline (no blank line added) ---
t2="$TMP_DIR/env-with-nl"
mkdir -p "$t2"
printf 'EXISTING_KEY=hello\n' > "$t2/.env"
(cd "$t2" && "$REPO_ROOT/prepare-env.sh" >/dev/null)
assert_eq "prepare-env does not add blank line when trailing newline exists" "3" "$(wc -l < "$t2/.env" | tr -d ' ')"

# --- Test 3: prepare-env.sh with empty .env (no leading blank line) ---
t3="$TMP_DIR/env-empty"
mkdir -p "$t3"
: > "$t3/.env"
(cd "$t3" && "$REPO_ROOT/prepare-env.sh" >/dev/null)
assert_eq "prepare-env does not add leading blank line on empty .env" "2" "$(wc -l < "$t3/.env" | tr -d ' ')"

# --- Test 4: prepare-compose.sh with .env missing trailing newline ---
t4="$TMP_DIR/compose-no-nl"
mkdir -p "$t4"
printf 'EXISTING_KEY=hello' > "$t4/.env"
GOCLAW_ENV_FILE="$t4/.env" "$REPO_ROOT/prepare-compose.sh" --quiet --skip-validation
assert_grep "prepare-compose preserves EXISTING_KEY on its own line" '^EXISTING_KEY=hello$' "$t4/.env"
assert_grep "prepare-compose writes COMPOSE_FILE on a new line" "^COMPOSE_FILE='.*'$" "$t4/.env"
assert_grep "prepare-compose writes GOCLAW_DIR on a new line" "^GOCLAW_DIR='.*'$" "$t4/.env"

# --- Test 5: prepare-compose.sh with .env having trailing newline (no blank line added) ---
t5="$TMP_DIR/compose-with-nl"
mkdir -p "$t5"
printf 'EXISTING_KEY=hello\n' > "$t5/.env"
GOCLAW_ENV_FILE="$t5/.env" "$REPO_ROOT/prepare-compose.sh" --quiet --skip-validation
assert_eq "prepare-compose does not add blank line when trailing newline exists" "3" "$(wc -l < "$t5/.env" | tr -d ' ')"

# --- Test 6: prepare-compose.sh with empty .env (no leading blank line) ---
t6="$TMP_DIR/compose-empty"
mkdir -p "$t6"
: > "$t6/.env"
GOCLAW_ENV_FILE="$t6/.env" "$REPO_ROOT/prepare-compose.sh" --quiet --skip-validation
assert_eq "prepare-compose does not add leading blank line on empty .env" "2" "$(wc -l < "$t6/.env" | tr -d ' ')"

echo ""
echo "Results: $pass passed, $fail failed"
[[ "$fail" -eq 0 ]]
