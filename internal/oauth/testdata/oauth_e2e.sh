#!/usr/bin/env bash
# End-to-end sign-in test against a running server (Go or Java) whose provider hosts resolve to the mock IdP
# (internal/oauth/mockidp/cmd/mockidp). Port of the Java tests oidc_e2e.sh and oidc_callback_test.sh, extended to
# the plain OAuth2 providers. Prints PASS/FAIL lines and normalized responses (OUT lines) so two servers can be
# compared with diff.
#
# Usage: oauth_e2e.sh <base URL> <database name>
# The server needs OAUTH2_* set as in the test: client ids ia-client, g-client, ms-client, dc-client, gh-client,
# tw-client, custom-client, and the custom provider at https://idp.mock/oidc/{authorize,token,userinfo}.
B=${1:-http://127.0.0.1:18102}; DB=${2:-pastefy_go_oauth}
C="curl -s --noproxy localhost,127.0.0.1"
RUN=$RANDOM$RANDOM
pass=0; fail=0
check() { if [ "$2" = "$3" ]; then echo "PASS $1"; pass=$((pass+1)); else echo "FAIL $1 (expected '$3' got '$2')"; fail=$((fail+1)); fi; }
sql() { mysql -uroot -N "$DB" -e "$1"; }
param() { echo "$1" | sed -E "s/.*[?&]$2=([^&]+).*/\1/" | python3 -c "import sys,urllib.parse;print(urllib.parse.unquote(sys.stdin.read().strip()))"; }
b64u() { printf '%s' "$1" | base64 -w0 | tr '+/' '-_' | tr -d '='; }
# Normalized headers: random values, dates and the port replaced, header names lower-cased, sorted
norm() { tr -d '\r' | grep -iv '^\(date\|connection\|transfer-encoding\|content-length\):' \
  | sed -E 's/(state|nonce|code_challenge)=[^&]+/\1=X/g; s/(pastefy_oidc_[a-z]+)=[^;]+/\1=X/; s/key=[A-Za-z0-9]{60}/key=KEY/; s/%3A[0-9]{5}%2F/%3APORT%2F/g' \
  | awk -F': ' 'NF>1{printf "%s: %s\n", tolower($1), substr($0, length($1)+3); next} {print}' | sort; }

oidc_run() { # provider sub name email [badpkce|badnonce]
  H=$($C -D - -o /dev/null "$B/api/v2/auth/oauth2/$1")
  LOC=$(echo "$H" | grep -i '^location' | tr -d '\r' | cut -d' ' -f2-)
  CK=$(echo "$H" | grep -i '^set-cookie: pastefy_oidc_' | sed -E 's/.*pastefy_oidc_[a-z]+=([^;]+).*/\1/' | tr -d '\r')
  ST=$(param "$LOC" state); NO=$(param "$LOC" nonce); CH=$(param "$LOC" code_challenge); CID=$(param "$LOC" client_id)
  [ "$5" = badpkce ] && CH="AAAA$CH"
  [ "$5" = badnonce ] && NO="other-nonce"
  CODE=$(b64u "$NO|$CH|$CID|$2|$3|$4")
  $C -D - -o /tmp/oauth_e2e_body -H "Cookie: pastefy_oidc_$1=$CK" "$B/api/v2/auth/oauth2/$1/callback?code=$CODE&state=$ST" | tr -d '\r'
}
key_of() { echo "$1" | grep -i '^location' | sed -E 's/.*key=([A-Za-z0-9]+).*/\1/'; }
status_of() { echo "$1" | head -1 | cut -d' ' -f2; }

for p in google microsoft; do
  echo "OUT start $p:"; $C -D - -o /dev/null "$B/api/v2/auth/oauth2/$p?remember=true" | norm
  R=$(oidc_run $p "$p-sub-$RUN" "Mason Test" "mason@example.com")
  echo "OUT callback $p:"; echo "$R" | norm; echo "OUT body: [$(cat /tmp/oauth_e2e_body)]"
  check "$p: full sign-in succeeds (302)" "$(status_of "$R")" "302"
  KEY=$(key_of "$R")
  check "$p: redirected to /auth with session key" "$(echo "$R" | grep -ci '^location: /auth?key=')" "1"
  check "$p: binding cookie cleared" "$(echo "$R" | grep -ci "set-cookie: pastefy_oidc_$p=; .*Max-Age=0")" "1"
  check "$p: user stored with provider" "$(sql "select auth_provider from pastefy_users where auth_id='$p-sub-$RUN'")" "$(echo $p | tr a-z A-Z)"
  check "$p: provider tokens not stored" "$(sql "select count(*) from pastefy_auth_keys where \`key\`='$KEY' and access_token is null and refresh_token is null and type='USER' and remember=0")" "1"
  check "$p: session works" "$($C -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $KEY" "$B/api/v2/user/keys")" "200"
  oidc_run $p "$p-sub-$RUN" "Mason Renamed" "new@example.com" >/dev/null
  check "$p: second sign-in reuses the same account" "$(sql "select count(*) from pastefy_users where auth_id='$p-sub-$RUN'")" "1"
  check "$p: profile refreshed" "$(sql "select concat(name,'/',email) from pastefy_users where auth_id='$p-sub-$RUN'")" "Mason Renamed/new@example.com"
  R=$(oidc_run $p s n e@x.com badpkce); check "$p: wrong PKCE verifier rejected" "$(status_of "$R")" "400"
  echo "OUT badpkce $p:"; echo "$R" | norm; echo "OUT body: $(cat /tmp/oauth_e2e_body)"
  R=$(oidc_run $p s n e@x.com badnonce); check "$p: ID token with wrong nonce rejected" "$(status_of "$R")" "400"
done
oidc_run microsoft "ms-guarani-$RUN" "Ñandutí" "x@example.com" >/dev/null
check "non-ASCII name gets a usable unique name" "$(sql "select unique_name from pastefy_users where auth_id='ms-guarani-$RUN'" | sed -E 's/[0-9]+$//')" "andut"

# Remember me through the callback
H=$($C -D - -o /dev/null "$B/api/v2/auth/oauth2/google?remember=true")
LOC=$(echo "$H" | grep -i '^location' | tr -d '\r' | cut -d' ' -f2-)
CK=$(echo "$H" | grep -i '^set-cookie: pastefy_oidc_' | sed -E 's/.*pastefy_oidc_[a-z]+=([^;]+).*/\1/' | tr -d '\r')
CODE=$(b64u "$(param "$LOC" nonce)|$(param "$LOC" code_challenge)|g-client|rem-$RUN|Rem|rem@example.com")
R=$($C -D - -o /dev/null -H "Cookie: pastefy_oidc_google=$CK; pastefy_remember=1" "$B/api/v2/auth/oauth2/google/callback?code=$CODE&state=$(param "$LOC" state)" | tr -d '\r')
echo "OUT remember callback:"; echo "$R" | norm
check "remember: redirect carries remember=1" "$(echo "$R" | grep -ci '^location: /auth?key=.*&remember=1$')" "1"
check "remember: key remembered" "$(sql "select remember from pastefy_auth_keys where \`key\`='$(key_of "$R")'")" "1"

# Callback rejections (oidc_callback_test.sh)
start() { H=$($C -D - -o /dev/null "$B/api/v2/auth/oauth2/$1"); st=$(echo "$H" | grep -i '^location' | sed -E 's/.*[?&]state=([^&]+).*/\1/' | tr -d '\r'); ck=$(echo "$H" | grep -i '^set-cookie: pastefy_oidc_' | sed -E 's/.*pastefy_oidc_[a-z]+=([^;]+).*/\1/' | tr -d '\r'); echo "$st $ck"; }
code() { $C -o /dev/null -w '%{http_code}' "$@"; }
for p in google microsoft; do
  check "$p: no state -> 400" "$(code "$B/api/v2/auth/oauth2/$p/callback?code=abc")" "400"
  check "$p: unknown state -> 400" "$(code "$B/api/v2/auth/oauth2/$p/callback?code=abc&state=forged")" "400"
  read st ck < <(start $p)
  check "$p: valid state but no cookie -> 400" "$(code "$B/api/v2/auth/oauth2/$p/callback?code=abc&state=$st")" "400"
  check "$p: state is single-use (replay with cookie) -> 400" "$(code -H "Cookie: pastefy_oidc_$p=$ck" "$B/api/v2/auth/oauth2/$p/callback?code=abc&state=$st")" "400"
  read st ck < <(start $p)
  check "$p: wrong cookie -> 400" "$(code -H "Cookie: pastefy_oidc_$p=wrong" "$B/api/v2/auth/oauth2/$p/callback?code=abc&state=$st")" "400"
  read st ck < <(start $p)
  check "$p: bogus code rejected by provider -> 400" "$(code -H "Cookie: pastefy_oidc_$p=$ck" "$B/api/v2/auth/oauth2/$p/callback?code=bogus&state=$st")" "400"
  read st ck < <(start $p)
  check "$p: user cancelled (error=access_denied) -> 400" "$(code -H "Cookie: pastefy_oidc_$p=$ck" "$B/api/v2/auth/oauth2/$p/callback?error=access_denied&state=$st")" "400"
done
read st ck < <(start google)
check "state from google not accepted on microsoft callback" "$(code -H "Cookie: pastefy_oidc_microsoft=$ck" "$B/api/v2/auth/oauth2/microsoft/callback?code=x&state=$st")" "400"

# Plain OAuth2 providers: code = base64url("id|name|email")
for spec in "interaapps|7$RUN|IA User" "discord|5$RUN|dcuser" "github|1$RUN|GH User" "twitch|8$RUN|twitchy" "oidc|c$RUN|Custom User"; do
  IFS='|' read p id name <<< "$spec"
  echo "OUT start $p:"; $C -D - -o /dev/null "$B/api/v2/auth/oauth2/$p" | norm
  CODE=$(b64u "$id|$name|$p@example.com")
  R=$($C -D - -o /tmp/oauth_e2e_body "$B/api/v2/auth/oauth2/$p/callback?code=$CODE" | tr -d '\r')
  echo "OUT callback $p:"; echo "$R" | norm; echo "OUT body: [$(cat /tmp/oauth_e2e_body)]"
  check "$p: sign-in succeeds" "$(status_of "$R")" "302"
  echo "OUT user $p: $(sql "select concat_ws('/', auth_provider, name, email, avatar, unique_name, type) from pastefy_users where auth_id='$id'" | sed "s/$RUN/RUN/g")"
  echo "OUT key $p: $(sql "select concat_ws('/', type, remember, access_token is not null, refresh_token is not null, scopes) from pastefy_auth_keys where \`key\`='$(key_of "$R")'")"
done
CODE=$(b64u "9$RUN|~|n@example.com")
$C -o /dev/null "$B/api/v2/auth/oauth2/github/callback?code=$CODE"
echo "OUT github null name: $(sql "select concat_ws('/', ifnull(name,'NULL'), unique_name) from pastefy_users where auth_id='9$RUN'" | sed -E 's/user[0-9]*$/userN/')"
for p in interaapps github oidc twitch discord; do
  echo "OUT refused $p: $($C -w ' %{http_code}' "$B/api/v2/auth/oauth2/$p/callback?code=deny")" | sed -E 's/key=[A-Za-z0-9]{60}/key=KEY/'
done
echo "OUT no code github: $($C -w ' %{http_code}' "$B/api/v2/auth/oauth2/github/callback")"

# InteraApps external access
J='-H Content-Type:application/json'
echo "OUT iaea wrong secret: $($C -w ' %{http_code}' $J -d '{"app_id":"ia-client","app_secret":"x","user_id":"7'$RUN'","app_scope_list":[]}' "$B/api/v2/auth/iaea")"
echo "OUT iaea unknown user: $($C -w ' %{http_code}' $J -d '{"app_id":"ia-client","app_secret":"ia-secret","user_id":"nobody","app_scope_list":[]}' "$B/api/v2/auth/iaea")"
echo "OUT iaea no scope list: $($C -w ' %{http_code}' $J -d '{"app_id":"ia-client","app_secret":"ia-secret","user_id":"7'$RUN'"}' "$B/api/v2/auth/iaea")"
K=$($C $J -d '{"app_id":"ia-client","app_secret":"ia-secret","user_id":"7'$RUN'","app_scope_list":["pastes:read","folders"]}' "$B/api/v2/auth/iaea")
check "iaea: key returned" "${#K}" "60"
echo "OUT iaea key row: $(sql "select concat_ws('/', type, scopes, ifnull(remember,'NULL'), ifnull(expires_at,'NULL')) from pastefy_auth_keys where \`key\`='$K'")"
echo "OUT iaea headers:"; $C -D - -o /dev/null $J -d '{"app_id":"ia-client","app_secret":"ia-secret","user_id":"7'$RUN'","app_scope_list":[]}' "$B/api/v2/auth/iaea" | norm
echo "RESULT pass=$pass fail=$fail"
