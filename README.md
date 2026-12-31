<p align="center">
    <a>
    <picture>
        <source media="(prefers-color-scheme: dark)" srcset="/.github/logo-white.svg">
        <source media="(prefers-color-scheme: light)" srcset="/.github/logo-black.svg" />
        <img src="/.github/logo-black.svg" width="200px" />
    </picture>
    </a>
</p>


<img src="./.github/screenshots/paste.png" width="100%" >

Pastefy is an open source alternative to Gists or Pastebin.<br>
This repository is a fork whose server is written in Go 1.27.5 (the upstream server is Java). It keeps the same API, settings and database tables, so an existing database works as it is.<br>
You want to share some code to your friends or just save it for yourself? Just paste it.

Try out the public instance https://pastefy.app <br>
Visit the docs for everything around Pastefy here: https://docs.pastefy.app

## Features
- Raw-Preview
- Copy Button
- Fork
- An API ([Docs](https://docs.pastefy.app/api/))
  - [Javascript/Typescript](https://github.com/interaapps/js-api-clients?tab=readme-ov-file#pastefy)
  - [Java](https://github.com/interaapps/pastefy-java-apiclient)
  - [Go](https://github.com/interaapps/pastefy-go-api)
- Log in
  - Folders 
  - See your created pastes
  - delete created pastes
- Create paste with `curl -F f=@file.txt pastefy.app`
- Extensions:
  - VS-Code
  - Raycast
- Previews for (file extension)
  - **[See examples here](https://pastefy.app/EByZpNoS)**
  - Markdown (.md)
  - Mermaid (.mermaid or .mmd)
  - SVG (.svg)
  - CSV (.csv)
  - GeoJSON (.geojson)
  - Diff (.diff)
  - calendar (.ics)
  - regex (.regex)
  - [Asciinema recordings](https://docs.pastefy.app/features/integrations/asciinema.html) (.cast) [(Example)](https://pastefy.app/ar9ehz8w)

## About this fork

This fork of [interaapps/pastefy](https://github.com/interaapps/pastefy) adds:

1. **New pastes default to Public** (web form, JSON API and `curl -F` uploads). You can still pick Unlisted or Private. Encrypted pastes switch to Unlisted automatically, because Pastefy never lists encrypted pastes publicly. A browser that saved Unlisted as its default under an earlier Pastefy is switched to Public once; a default picked after that is kept.
2. **Google sign-in over OpenID Connect (OIDC)**, which works with personal Google accounts.
3. **Microsoft sign-in over OIDC**, which works with personal Microsoft accounts.
4. **Local username/password sign-in** with an `admin` account (password from an environment variable, or generated into an owner-only file), a `set-password` command-line tool, **Change password** in account settings, a **Sign in** menu with self-service **registration**, and **password reset by an emailed code**.
5. **Admin delete everywhere**: admins see a trash icon on every paste card (Explore, tags, search, profiles, folders, stars, the admin list) and on the paste page, including anonymous public pastes. The server checks the admin role on every delete. On the admin **Pastes** page, admins can also move any paste or file upload into any user's folder (it keeps its owner), change any paste's visibility (a paste with no owner can't be made Private, because nobody could open it), and every count on the admin home opens its list (pastes, signed-in users' pastes, S3 pastes, folders, users, tags). Admins see **Explore** on their home page next to **Admin**.
6. **Expiry prefill**: turning on "Expires" fills in 24 hours from now instead of leaving the date blank.
7. **Community tagging**: any signed-in user can add, change or remove tags on any public paste, and on any paste they own whatever its visibility. The server enforces this. Set `PASTEFY_ANONYMOUS_TAG_EDITING=true` to let signed-out visitors edit tags on public pastes too (default `false`).
8. **File uploads** next to text pastes, up to 10 MB by default (`PASTEFY_UPLOAD_MAX_SIZE`), with the same title, tags, visibility, expiry, folders, comments and stars as a paste.
9. **Time zones**: every signed-in user can pick a time zone in **Settings → Account**. Every time in the web interface shows its zone (for example `Dec 28, 2026, 6:13 PM PST`), and every server log line starts with a full timestamp and zone.
10. **Remember me** on sign-in, off by default. Without it, the session ends when the browser closes or after 8 hours without activity; with it, it lasts 30 days. Signing out ends the session on the server.
11. **New folder** in the editor's folder picker (the gear's settings), so a paste can be filed in a new folder without leaving the editor. **Delete folder** asks first and warns how many of the owner's pastes will be deleted with it and how many of other people's pastes will be kept.
12. **Tools on the signed-in home**: signed-in users see the same **Preview**, **Convert** and **Utilities** tool links as the signed-out home page, plus **API docs**.

See [CHANGELOG.md](CHANGELOG.md) for the full list. This fork is versioned **7.0.0**: the switch to Public-by-default changes what existing API and `curl` clients get, and API timestamps are now ISO-8601 in UTC, so it's a major version under [Semantic Versioning](https://semver.org/).

### How sign-in is secured

- Google and Microsoft use the authorization code flow with **PKCE** (S256), a single-use **state** value tied to your browser by an HttpOnly, SameSite=Lax cookie (Secure when `SERVER_NAME` is https), and a **nonce**.
- The ID token's signature is checked against the provider's published keys (RS256 only), along with issuer, audience, expiry and nonce. Accounts are matched on the provider's stable subject ID, never on email address.
- Google and Microsoft access and refresh tokens are not stored. Pastefy keeps only its own session key.
- The other providers (Discord, GitHub, Twitch, InteraApps and custom OAuth) also use a single-use **state** value tied to the browser by an HttpOnly, SameSite=Lax cookie. A callback without a matching state, without a code, or with a code the provider rejects is refused, and never creates an account.
- After any provider sign-in, the browser gets a single-use code that works for 60 seconds, not the session key, so the key never appears in the address bar, browser history or proxy logs.
- Local passwords are hashed with **Argon2id** (m=19 MiB, t=2, p=1). There are no password strength rules yet: no minimum length and no character requirements. Any non-empty password of up to 256 characters is accepted (counted in UTF-16 code units, so an emoji counts as 2). This applies to registration, password reset, **Change password**, `admin set-password` and `PASTEFY_LOCAL_ADMIN_PASSWORD`. A `PASTEFY_LOCAL_ADMIN_PASSWORD` longer than that stops the admin account from being created, with an error in the log that doesn't show the value; one made only of spaces counts as unset.
- After 10 failed logins for a username from one client address, or 20 failed logins of any kind from one client address, local login from that address is refused for 15 minutes. Wrong passwords from other addresses can't lock an account. One client address can register 10 accounts an hour and request 10 password resets an hour; one email address gets at most 3 reset emails an hour. Behind a reverse proxy, set `PASTEFY_TRUSTED_PROXIES` (see [Running behind a reverse proxy](#running-behind-a-reverse-proxy)), or every visitor shares the proxy's address and these limits.
- Password reset codes are 8 random characters, expire after 15 minutes, are stored only as a SHA-256 hash, and stop working after 5 wrong guesses. Asking for a reset gives the same answer whether or not the email has an account. A successful reset signs out every browser session; API keys and access tokens keep working.
- Changing the password signs out the account's other browser sessions. API keys and access tokens keep working.
- Client IDs, secrets, SMTP credentials and the initial admin password come only from environment variables or `.env`, and are never written to the log. The repository contains no secrets.

> `SERVER_NAME` must be the exact public origin of your instance, for example `https://paste.example.com` (scheme, host and port if not default, and no trailing slash). The redirect URIs below are built from it, and they must match the provider registration character for character.

### Google sign-in

1. Open the [Google Cloud Console](https://console.cloud.google.com/), then create or select a project.
2. Go to **Google Auth Platform → Branding**. Set an app name and a support email.
3. Under **Audience**, choose **External**. While the app is in *Testing*, add the Google account(s) you will sign in with as **test users**. You can also publish the app. It asks only for `openid`, `email` and `profile`, which are non-sensitive scopes.
4. Under **Clients**, click **Create client**, choose **Web application**, and add this **Authorized redirect URI**:
   ```
   {SERVER_NAME}/api/v2/auth/oauth2/google/callback
   ```
   For example `https://paste.example.com/api/v2/auth/oauth2/google/callback`. Google requires https here, except for `http://localhost`.
5. Copy the client ID and client secret into your environment:
   ```properties
   OAUTH2_GOOGLE_CLIENT_ID=1234567890-abc.apps.googleusercontent.com
   OAUTH2_GOOGLE_CLIENT_SECRET=GOCSPX-...
   ```
The Google sign-in screen always lets you pick which signed-in Google account to use (`prompt=select_account`), which helps if your browser is signed in to several accounts.

### Microsoft sign-in

1. Open the [Microsoft Entra admin center](https://entra.microsoft.com/) (or the Azure portal), then go to **App registrations → New registration**. If you're asked for a directory, a free Azure account creates one.
2. Under **Supported account types**, choose **Personal Microsoft accounts only** (for outlook.com, hotmail.com and live.com accounts).
3. Under **Redirect URI**, choose platform **Web** and enter:
   ```
   {SERVER_NAME}/api/v2/auth/oauth2/microsoft/callback
   ```
4. Click **Register**. Copy the **Application (client) ID** from the Overview page.
5. Go to **Certificates & secrets → New client secret**. Copy the secret's **Value**, not its Secret ID. Note the expiry date and rotate the secret before it expires.
6. Set:
   ```properties
   OAUTH2_MICROSOFT_CLIENT_ID=00000000-0000-0000-0000-000000000000
   OAUTH2_MICROSOFT_CLIENT_SECRET=...
   OAUTH2_MICROSOFT_TENANT=consumers
   ```
   Keep `consumers` for a registration that allows personal accounts only. If you registered for "any Entra ID tenant and personal accounts", use `common`. For work or school accounts only, use `organizations` or your tenant ID.

No extra API permissions are needed. The `openid`, `email` and `profile` scopes are always allowed.

### Local login and the admin account

Local login is on by default (`PASTEFY_LOCAL_AUTH=true`). On start, if no local account named `admin` exists (change the name with `PASTEFY_LOCAL_ADMIN_USERNAME`), Pastefy creates one. This happens the same way on a fresh install and on a database migrated from upstream Pastefy.

- **`PASTEFY_LOCAL_ADMIN_PASSWORD` set:** that value is the admin's password, ready to use. The variable only creates the account; later changes to it are ignored, so change the password in the web interface or with the command below.
- **Variable not set:** Pastefy generates a random 24-character password and writes it to a file that only its owner can read (mode `0600`). The log shows the file's path, never the password. The default path is `admin-initial-password` in the working directory (`/admin-initial-password` in the Docker image); set `PASTEFY_LOCAL_ADMIN_PASSWORD_FILE` to choose another, for example a mounted volume.
  ```bash
  docker compose exec pastefy cat /admin-initial-password
  ```
  The file is deleted automatically as soon as the admin password is changed, from the web interface or the command line.

**Change a password from the command line** (works for `admin` and any other local account, and creates the admin account if it's missing):
```bash
# Prompts twice without echoing; the password is never printed or logged
docker compose exec -it pastefy pastefy admin set-password
docker compose exec -it pastefy pastefy admin set-password --username alice

# For scripts: read the password from standard input
printf '%s\n' "$NEW_PASSWORD" | docker compose exec -T pastefy pastefy admin set-password --stdin
```
Without Docker, run `./pastefy admin set-password` from the directory that has your `.env`. Setting a password this way signs that account out of its browser sessions.

**Change a password in the web interface:** signed-in local users open the user menu, then **Account settings** (or **Settings → Account**), and use **Change password**. It asks for the current password and signs the account out on other devices.

To turn off local login, set `PASTEFY_LOCAL_AUTH=false`. To make another account an admin as well (local, Google or Microsoft), sign in with it once, then promote it in **/admin → Users**, or set `type` to `ADMIN` for it in `pastefy_users`.

### Registration

Signed-out visitors see a **Sign in** menu at the top right with **Sign in** and **New user? Register here**. Registration asks for a username (3 to 32 characters: letters, numbers, `.`, `_`, `-`), an email address and a password, then signs the new user in. Usernames and emails are case-insensitive and must be unique among local accounts. If `PASTEFY_GRANT_ACCESS_REQUIRED=true`, new accounts wait for an admin to approve them, the same as Google or Microsoft sign-ups.

Set `PASTEFY_LOCAL_REGISTRATION=false` to turn registration off (the admin and existing local accounts can still sign in).

### Password reset by email

When SMTP is configured, the sign-in dialog shows **Forgot password?**. The user enters their email address, receives a code, enters it, then sets a new password. The email address is used only for this. Without SMTP settings the link is hidden and the reset endpoints are off. The bootstrap admin account has no email address, so it can't use email reset; use `admin set-password` instead.

```properties
SMTP_HOST=smtp.example.com
SMTP_PORT=587                 # default 587 for starttls, 465 for ssl
SMTP_SECURITY=starttls        # starttls (default), ssl, or none (only for a relay on a trusted network)
SMTP_USERNAME=pastefy@example.com
SMTP_PASSWORD=app-password-or-api-key
SMTP_FROM=Pastefy <pastefy@example.com>
```

With `starttls` and `ssl`, the server's certificate and hostname are checked. Gmail and Microsoft 365 need an app password or an SMTP relay service; most transactional mail services (for example Amazon SES, Mailgun, Postmark or SendGrid) give you SMTP credentials to put here.

### File uploads

The editor has a **Text / File** switch. In **File** mode you drop a file on the box or choose one, and it gets the same title (the file name by default), visibility, expiry, folder and tags as a paste. Uploaded files can't be password protected or encrypted. The paste page shows the file's name, size, type and SHA-256 with a **Download** button, and a preview for PNG, JPEG, GIF and WebP images. The owner can change a file paste's details later, but not replace the file.

```properties
PASTEFY_UPLOAD_MAX_SIZE=10MB   # per file; accepts KB, MB, GB (binary: 1 MB = 1,048,576 bytes) or plain bytes; 0 turns uploads off
PASTEFY_UPLOAD_DIR=uploads     # where files are stored; /uploads in the Docker image unless you set it
```

Files are kept on disk, so mount `PASTEFY_UPLOAD_DIR` on a volume (`docker-compose.yml` does this). They are not moved to S3, even when optional S3 storage is set up for pastes.

From the API or a script:
```bash
curl -H "Authorization: Bearer $PASTEFY_API_KEY" \
  -F file=@report.pdf -F visibility=UNLISTED -F tags=reports,q4 -F expire_at=2027-01-31T00:00:00Z \
  https://paste.example.com/api/v2/paste/file
# Download: GET /api/v2/paste/{id}/file  (the paste's raw URL serves the file too)
```

How uploaded files are kept from running in the browser:
- The size limit is enforced on the server: a request that declares a larger body is refused before it is read, and the body is counted as it arrives, so a request without `Content-Length` is cut off too.
- Downloads always come with `Content-Disposition: attachment`, `Content-Type: application/octet-stream`, `X-Content-Type-Options: nosniff`, `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'; sandbox` and `Cross-Origin-Resource-Policy: same-origin`, so a browser saves the file instead of rendering it in Pastefy's origin.
- Only PNG, JPEG, GIF and WebP are ever shown inline, and only when the file's first bytes say so; the uploader's declared type is never used to serve the file. SVG, HTML and everything else are download only.
- Files are stored under a path built from the paste ID, never from the uploaded file name. The name is cleaned (folders, control characters and text-direction characters removed) and only used for display and the download name. The upload directory is readable by its owner only, and partial uploads are deleted.
- Deleting a paste, or its expiry, deletes the file.

For more isolation you can serve Pastefy from its own domain, separate from other sites you host, so that a downloaded file opened later can't reach their cookies.

### Running behind a reverse proxy

Sign-in limits and `RATELIMITER_*` count requests per client address. Behind a reverse proxy, such as the one on a Synology NAS, every request arrives from the proxy. List the proxy's addresses so Pastefy reads the client's address from `X-Forwarded-For` instead:

```env
PASTEFY_TRUSTED_PROXIES=172.16.0.0/12,127.0.0.1   # comma-separated IP addresses or CIDR ranges
```

For a request from one of those addresses, the client is the right-most address in `X-Forwarded-For` that isn't a trusted proxy. `X-Forwarded-For` from anywhere else is ignored, because a client can write anything there. Set only the addresses your proxy connects from; with Docker, that is usually the Docker network's gateway.

### Text paste size

`PASTEFY_PASTE_MAX_SIZE` (default `10MB`) is the largest text paste, counted in UTF-8 bytes, for the editor, the API and `curl -F` uploads. `0` means no limit, as before 7.0.0. Larger requests are refused with 413 before they're read into memory, and a JSON request without a `Content-Length` is refused with 411 (file uploads can still stream).

### Slow connections

A request's body is received in full before Pastefy starts handling it, so slow or stalled uploads don't use up the server's request slots. This covers bodies up to the largest request Pastefy accepts, and at most 64 MB. A request's headers have to arrive within 30 seconds, an idle kept-alive connection is closed after 60 seconds, and a connection that sends and receives nothing for 5 minutes is closed, even mid-request. If you set `PASTEFY_PASTE_MAX_SIZE=0` or an upload limit over 63 MB, larger bodies are still read while they're handled.

### Time zones

Signed-in users pick a time zone in **Settings → Account** (also **Account settings** in the user menu). **Automatic** follows the device's zone, and signed-out visitors always see their device's zone. Every time in the web interface shows its zone after it, and the expiry picker shows times in that zone and names it. Analytics charts show hours in your zone and longer periods as UTC dates, because they're counted in UTC.

The API sends every timestamp as ISO-8601 in UTC, for example `2026-12-29T02:13:00Z`. `expire_at` accepts ISO-8601 with an offset (`2026-12-30T02:00:00Z` or `2026-12-29T18:00:00-08:00`); the older `2026-12-30 02:00:00` form still works and is read in the server's time zone.

Server log lines start with a full timestamp and zone, for example `2026-12-28T18:13:00.123-08:00[America/Los_Angeles]`. The zone is the server's (UTC in the Docker image). To log in another zone, set `PASTEFY_LOG_TIMEZONE` to an IANA name such as `America/Los_Angeles`. This must be a real environment variable, not a `.env` entry, because logging starts before `.env` is read. Don't change the server's `TZ` on an existing install to get local log times: the database driver reads stored times in the server's zone, so every stored time would shift.

### Sessions and Remember me

The sign-in dialog has **Remember me**, off by default. It applies to the password form and to the Google, Microsoft and other provider buttons.

| | Remember me off (default) | Remember me on |
|---|---|---|
| Kept by the browser | Until the browser closes (a cookie with no expiry date, shared by all tabs) | Across restarts (local storage) |
| Ended by the server | After `PASTEFY_SESSION_IDLE_MINUTES` without a request (default 480, which is 8 hours), or `PASTEFY_SESSION_MAX_HOURS` after sign-in (default 12) | `PASTEFY_REMEMBER_ME_DAYS` after sign-in (default 30) |

- **Sign out** ends the session on the server, so a copied key stops working.
- Changing or resetting a password ends all other browser sessions, remembered ones included. API keys and access tokens keep working.
- API keys aren't affected by the time limits.
- A new account starts with a session that isn't remembered.
- Sessions created before 7.0.0 had no end date. After the upgrade they are treated as remembered, and end 30 days after their first use.
- The browser-session cookie holds the same key that's sent in the `Authorization` header. The server never reads it, so it can't be used for cross-site requests. It is `SameSite=Strict`, and `Secure` on https.
- For provider sign-in, the choice is carried through the provider's redirect in a 10-minute `HttpOnly`, `SameSite=Lax` cookie.

### Upgrading an existing Pastefy database

Start the fork with `PASTEFY_AUTOMIGRATE` left at its default (`true`). It adds the `password_hash` and `time_zone` columns to `pastefy_users`, the new `MICROSOFT` and `LOCAL` values to `pastefy_users.auth_provider`, the `remember`, `expires_at` and `last_used_at` columns to `pastefy_auth_keys`, and the `pastefy_password_reset_codes` and `pastefy_paste_files` tables. The admin account is created on the first start, as described above. Existing Google users keep their accounts, because Google's OIDC subject is the same ID the old Google login stored.

Pending Google and Microsoft logins are kept in memory for 10 minutes. If you run more than one instance behind a load balancer, use sticky sessions.


# Overview
- [Screenshots](#Screenshots)
- Deploy
  - [Docker](https://docs.pastefy.app/self-hosting/installation/docker.html)
  - [Docker-Compose](https://docs.pastefy.app/self-hosting/installation/docker-compose.html)
  - [Container-Less](#Container-Less)
- [Configuration](https://docs.pastefy.app/self-hosting/configuration.html)
- [Develop](#Develop)
- [API](https://docs.pastefy.app/api/)

# Screenshots
<img src="./.github/screenshots/home.png" width="46%" >
<img src="./.github/screenshots/paste.png" width="46%" >
<img src="./.github/screenshots/new.png" width="46%" >
<img src="./.github/screenshots/fullscreen.png" width="46%" >

## Deploy

See [Self-Hosting](https://docs.pastefy.app/self-hosting/index.html) for more options.

### Container-Less
Needs Go 1.27.5 and Node.js. The web app is built into `web/dist/app` and compiled into the server binary.
```bash
git clone https://github.com/masonsmorales/pastefy-go.git
cd pastefy-go/frontend
npm install
npm run build
cd ..
go build -o pastefy ./cmd/pastefy
cp .env.example .env
nano .env
./pastefy start
```
`./pastefy --help` lists the other commands (`automigrate`, `admin set-password`, and the Elasticsearch and S3 storage tools).
Using intelliJ? Look at [Develop](#Develop)

## Configuration
See [Configuration](https://docs.pastefy.app/self-hosting/configuration.html) for all options.

### Environment variables

Each setting can be an environment variable or a line in a `.env` file in the working directory. The defaults below are the values the code uses when a variable isn't set.

On start, Pastefy checks every setting with a fixed form (true/false, numbers, sizes, choices, URLs). A value it doesn't accept is logged as an error that names the variable, for example `CONFIG ERROR: PASTEFY_PUBLIC_PASTES="maybe" isn't valid (expected true or false). Using the default instead: true.`, and the default is used, so the server keeps running. The exception is `DATABASE_DRIVER`, whose default `none` stops the server. In `.env`, a line can have a comment after the value (`PASTEFY_ANONYMOUS_TAG_EDITING="true" # let visitors tag`); on an unquoted value a `#` starts a comment only after a space. Single quotes are taken literally, and double quotes allow `\"`, `\\`, `\n` and `\t`. A line Pastefy can't read is logged as `CONFIG ERROR: .env line N ...` (never with its value) and skipped. Real environment variables win over `.env`. Before a value is checked, spaces and one pair of surrounding quotes (`"..."` or `'...'`) are removed, so `PASTEFY_ANONYMOUS_TAG_EDITING="true"` works as an environment variable too. An empty value counts as unset. Free text (names, paths, passwords, keys and other secrets) isn't checked or changed, and secret values never appear in the log.

**Server**

| Variable | Default | Accepted values |
|---|---|---|
| `HTTP_SERVER_PORT` | `80` | 1 to 65535 |
| `SERVER_NAME` | `http://localhost` | the public origin as an `http://` or `https://` URL, no trailing slash |
| `HTTP_SERVER_CORS` | not set (no CORS header) | an origin, or `*` |
| `HTTP_SERVER_TMP` | not set | has no effect (uploads are written to `PASTEFY_UPLOAD_DIR/tmp`) |
| `HTTP_SERVER_MIN_THREADS` | `8` | a whole number of at least 1 |
| `HTTP_SERVER_MIN_MAXTHREADS` | CPU count × `HTTP_SERVER_MIN_MAXTHREADS_CPU_MULTIPLIER` | a whole number of at least 1 |
| `HTTP_SERVER_MIN_MAXTHREADS_CPU_MULTIPLIER` | `4` | a whole number of at least 1 |
| `PASTEFY_LOG_TIMEZONE` | the server's time zone | an IANA name such as `America/Los_Angeles`; only as a real environment variable, not in `.env` |
| `PASTEFY_DEV` | `false` | `true` or `false` |

The three `HTTP_SERVER_MIN_*` variables set how many requests the server handles at once: the larger of `HTTP_SERVER_MIN_THREADS` and `HTTP_SERVER_MIN_MAXTHREADS` (16 on a 4-CPU machine with the defaults). Further requests wait for a free slot. The Java server used the same number as its worker thread count; the start-up log line shows the value.

**Database**

| Variable | Default | Accepted values |
|---|---|---|
| `DATABASE_DRIVER` | `none` (the server won't start) | `mysql` or `sqlite` |
| `DATABASE_HOST` | `localhost` | host name |
| `DATABASE_PORT` | `3306` | 1 to 65535 |
| `DATABASE_NAME` | `app` | database name |
| `DATABASE_USER` | `root` | user name |
| `DATABASE_PASSWORD` | empty | password |
| `DATABASE_FILE` | `sb.sqlite` | SQLite file path |
| `DATABASE_POOL_MIN` | `20` | a whole number of at least 1 |
| `DATABASE_POOL_MAX` | `50` | a whole number of at least 1 |
| `DATABASE_CUSTOMPARAMS_CACHE_PREP_STMTS`, `..._USE_SERVER_PREP_STMTS`, `..._CACHE_RESULT_SET_METADATA`, `..._CACHE_SERVER_CONFIGURATION`, `..._MAINTAIN_TIME_STATS` | not set | `true` or `false`; checked but ignored (they were options of the Java MySQL driver) |
| `DATABASE_CUSTOMPARAMS_PREP_STMT_CACHE_SIZE`, `..._PREP_STMT_CACHE_SQL_LIMIT` | not set | a whole number of at least 0; checked but ignored |
| `PASTEFY_AUTOMIGRATE` | `true` | `true` or `false` |

**Sign-in and sessions**

| Variable | Default | Accepted values |
|---|---|---|
| `OAUTH2_INTERAAPPS_CLIENT_ID`, `OAUTH2_GITHUB_CLIENT_ID`, `OAUTH2_GOOGLE_CLIENT_ID`, `OAUTH2_MICROSOFT_CLIENT_ID`, `OAUTH2_DISCORD_CLIENT_ID`, `OAUTH2_TWITCH_CLIENT_ID`, `OAUTH2_OIDC_CLIENT_ID` | `NONE` (provider off) | the provider's client ID |
| `OAUTH2_*_CLIENT_SECRET` (same providers) | not set | the provider's client secret |
| `OAUTH2_MICROSOFT_TENANT` | `consumers` | `consumers`, `common`, `organizations`, a tenant ID or a domain |
| `OAUTH2_OIDC_AUTH_ENDPOINT`, `OAUTH2_OIDC_TOKEN_ENDPOINT`, `OAUTH2_OIDC_USERINFO_ENDPOINT` | not set | `http://` or `https://` URLs |
| `PASTEFY_LOCAL_AUTH` | `true` | `true` or `false` |
| `PASTEFY_LOCAL_REGISTRATION` | `true` | `true` or `false` |
| `PASTEFY_LOCAL_ADMIN_USERNAME` | `admin` | user name |
| `PASTEFY_LOCAL_ADMIN_PASSWORD` | not set (a random password is written to the file below) | up to 256 characters |
| `PASTEFY_LOCAL_ADMIN_PASSWORD_FILE` | `admin-initial-password` | file path |
| `PASTEFY_GRANT_ACCESS_REQUIRED` | `false` | `true` or `false` |
| `PASTEFY_SESSION_IDLE_MINUTES` | `480` (8 hours) | a whole number of at least 1 |
| `PASTEFY_SESSION_MAX_HOURS` | `12` | a whole number of at least 1 |
| `PASTEFY_REMEMBER_ME_DAYS` | `30` | a whole number of at least 1 |

**Pastes and access**

| Variable | Default | Accepted values |
|---|---|---|
| `PASTEFY_LOGIN_REQUIRED` | `false` | `true` or `false`; `true` requires a sign-in to open, list, preview or create pastes, and to see tags, profiles and folders |
| `PASTEFY_LOGIN_REQUIRED_CREATE` | `false` | `true` or `false` |
| `PASTEFY_PUBLIC_PASTES` | `true` | `true` or `false` |
| `PASTEFY_LIST_PASTES` | `false` | `true` or `false` |
| `PASTEFY_PUBLIC_STATS` | `false` | `true` or `false` |
| `PASTEFY_ANONYMOUS_TAG_EDITING` | `false` | `true` or `false` |
| `PASTEFY_ENCRYPTION_DEFAULT` | `false` | `true` or `false` |
| `PASTEFY_PAGINATION_PAGE_LIMIT` | `50` (the page size when a request gives none; when set, it also caps `page_limit`) | a whole number of at least 1 |
| `PASTEFY_UPLOAD_MAX_SIZE` | `10MB` | a size such as `10MB`, `512KB`, `1GB` or a number of bytes; `0` turns uploads off |
| `PASTEFY_UPLOAD_DIR` | `uploads` | folder path |
| `PASTEFY_PASTE_MAX_SIZE` | `10MB` | a size such as `10MB`, `512KB` or a number of bytes; `0` means no limit |
| `PASTEFY_TRUSTED_PROXIES` | not set (the connection's address is the client) | comma-separated IP addresses or CIDR ranges, such as `172.16.0.0/12,127.0.0.1` |
| `RATELIMITER_MILLIS` | not set (rate limiting off) | a whole number of at least 1; when set, each client address may create `RATELIMITER_LIMIT` pastes or comments per this many milliseconds |
| `RATELIMITER_LIMIT` | `5` | a whole number of at least 1 |

**Appearance and link previews**

| Variable | Default | Accepted values |
|---|---|---|
| `PASTEFY_INFO_CUSTOM_NAME` | not set | text |
| `PASTEFY_INFO_CUSTOM_LOGO` | not set | image URL |
| `PASTEFY_INFO_CUSTOM_FOOTER` | empty | `Label=URL` pairs separated by commas |
| `PASTEFY_CUSTOM_HEADER` | empty | HTML |
| `PASTEFY_CUSTOM_BODY` | empty | HTML |
| `PASTEFY_META_TAGS` | `false` | `true` or `false` |
| `PASTEFY_META_TAGS_PREVIEW_LENGTH` | `4096` | a whole number of at least 0 |

**Email (password reset)**

| Variable | Default | Accepted values |
|---|---|---|
| `SMTP_HOST` | empty (reset off) | host name |
| `SMTP_PORT` | `587`, or `465` when `SMTP_SECURITY` is `ssl` | 1 to 65535 |
| `SMTP_SECURITY` | `starttls` | `starttls`, `ssl` or `none` |
| `SMTP_USERNAME` | empty | user name |
| `SMTP_PASSWORD` | empty | password |
| `SMTP_FROM` | empty (reset off) | sender address |

**Search, cache and storage**

| Variable | Default | Accepted values |
|---|---|---|
| `ELASTICSEARCH_URL` | not set (Elasticsearch off) | `http://` or `https://` URL |
| `ELASTICSEARCH_USER` | `elastic` (used only when `ELASTICSEARCH_PASSWORD` is also set) | user name |
| `ELASTICSEARCH_PASSWORD` | `changeme` (used only when `ELASTICSEARCH_USER` is also set) | password |
| `ELASTICSEARCH_API_KEY` | `elastic` (used when user and password aren't both set) | API key |
| `REDIS_HOST` | not set (Redis off) | host name |
| `REDIS_PORT` | `6379` | 1 to 65535 |
| `REDIS_POOL_MAX` | `128` | a whole number of at least 1 |
| `REDIS_POOL_MAX_IDLE` | `64` | a whole number of at least 0 |
| `REDIS_POOL_MIN_IDLE` | `16` | a whole number of at least 0 |
| `REDIS_POOL_TEXT_ON_BORROW` | `true` | `true` or `false`; checked but ignored |
| `REDIS_POOL_TEST_WHILE_IDLE` | `true` | `true` or `false`; checked but ignored |
| `REDIS_POOL_TIME_BETWEEN_EVICTION_MILLIS` | `30000` | a whole number; checked but ignored |
| `REDIS_POOL_MIN_EVICTABLE_IDLE_TIME_MILLIS` | `60000` | a whole number |
| `REDIS_POOL_TIMEOUT` | `1000` | a whole number of at least 0 |
| `MINIO_SERVER` | not set (S3 storage off) | endpoint |
| `MINIO_ACCESS_KEY`, `MINIO_SECRET_KEY` | not set | credentials |
| `MINIO_BUCKET` | `pastefy` | bucket name |
| `MINIO_REGION` | not set | region |
| `MINIO_POOL` | `50` | a whole number of at least 1 |
| `MINIO_PASTESIZE_THRESHOLD` | `-1` (every paste goes to S3) | a whole number of at least -1 |
| `SERVER_BUCKET` | not set | bucket name used for older S3 pastes that don't record one |

**AI**

| Variable | Default | Accepted values |
|---|---|---|
| `AI_PROVIDER` | not set (chosen from whichever token is set) | `anthropic` or `google` |
| `AI_ANTHROPIC_TOKEN`, `AI_GOOGLE_TOKEN` | not set (AI off) | API token |
| `AI_MODEL` | `claude-3-haiku-20240307` (Anthropic) or `gemini-2.5-flash-lite` (Google) | model name |
| `AI_ENGAGEMENT_THRESHOLD` | `100` | a whole number of at least 1 |
| `AI_JOB_WORKERS` | `2` | a whole number of at least 1 |
| `AI_JOB_POLL_INTERVAL_MILLIS` | `5000` | a whole number of at least 1 |
| `AI_JOB_SWEEPER_ENABLED` | `false` | `true` or `false` |
| `AI_JOB_SWEEP_INTERVAL_MILLIS` | `300000` | a whole number of at least 1 |
| `AI_JOB_LEASE_SECONDS` | `120` | a whole number of at least 1 |
| `AI_JOB_MAX_ATTEMPTS` | `3` | a whole number of at least 1 |
| `AI_JOB_RETRY_DELAY_SECONDS` | `60` | a whole number of at least 0 |

**Analytics**

| Variable | Default | Accepted values |
|---|---|---|
| `ANALYTICS_CLICKHOUSE_URL` | not set (analytics off) | `http://` or `https://` URL |
| `ANALYTICS_CLICKHOUSE_DATABASE` | `default` | database name |
| `ANALYTICS_CLICKHOUSE_TABLE` | `pastefy_analytics_visits` | table name |
| `ANALYTICS_CLICKHOUSE_USER` | `default` | user name |
| `ANALYTICS_CLICKHOUSE_PASSWORD` | empty | password |
| `ANALYTICS_CLICKHOUSE_AUTOMIGRATE` | `true` | `true` or `false` |
| `ANALYTICS_RETENTION_DAYS` | `90` | a whole number of at least 1 |
| `ANALYTICS_BATCH_SIZE` | `1000` | a whole number of at least 1 |
| `ANALYTICS_FLUSH_INTERVAL_MILLIS` | `1000` | a whole number of at least 1 |
| `ANALYTICS_QUEUE_CAPACITY` | `100000` | a whole number of at least 1 |
| `ANALYTICS_HTTP_CONNECT_TIMEOUT_MILLIS` | `2000` | a whole number of at least 1 |
| `ANALYTICS_HTTP_REQUEST_TIMEOUT_MILLIS` | `5000` | a whole number of at least 1 |
| `ANALYTICS_IP_HASH_SALT` | not set | secret salt |
| `ANALYTICS_IP_SOURCE` | `direct` | `direct`, `x-forwarded-for`, `xff`, `cloudflare` or `cf-connecting-ip` |
| `ANALYTICS_IP_HEADER` | empty (use `ANALYTICS_IP_SOURCE`) | header name |
| `ANALYTICS_GEOIP_MMDB_PATH` | empty | GeoIP database path |
| `ANALYTICS_TRACK_BOTS` | `true` | `true` or `false` |

### Adding login
You can choose between [INTERAAPPS](https://accounts.interaapps.de/developers) (best integration), [GOOGLE](#google-sign-in), [MICROSOFT](#microsoft-sign-in), [GITHUB](https://docs.github.com/en/developers/apps/building-oauth-apps/creating-an-oauth-app), [DISCORD](https://discord.com/developers/docs/topics/oauth2) or [TWITCH](https://dev.twitch.tv/docs/authentication) for the provider (You can use all of them at the same time).
```properties
OAUTH2_${provider}_CLIENT_ID=${client_id}
OAUTH2_${provider}_CLIENT_SECRET=${client_secret}
```
#### Example
```properties
OAUTH2_INTERAAPPS_CLIENT_ID=dan3q9n
OAUTH2_INTERAAPPS_CLIENT_SECRET=ASDFASDF
```


#### Custom OIDC Example
```properties
OAUTH2_OIDC_CLIENT_ID=CLIENT_ID
OAUTH2_OIDC_CLIENT_SECRET=SECRET
OAUTH2_OIDC_AUTH_ENDPOINT=https://accounts.interaapps.de/auth/oauth2
OAUTH2_OIDC_TOKEN_ENDPOINT=https://accounts.interaapps.de/api/v2/authorization/oauth2/access_token
OAUTH2_OIDC_USERINFO_ENDPOINT=https://accounts.interaapps.de/api/v2/oidc/userinfo
```

## Develop

#### Server
```bash
go test ./...                      # unit and end-to-end tests (SQLite; no database server needed)
go run ./cmd/pastefy start         # reads .env from the current directory
```
The code is in `cmd/pastefy` (the command) and `internal/` (one package per area: `config`, `store` for the database, `httpx` for routing, `auth`, `oauth`, `pastes`, `api`, `integrations`).

#### Build the frontend into the server
```bash
cd frontend
npm install
npm run build    # writes ../web/dist/app, which go build embeds
```

#### Frontend
Run the server on port 1337 and then go to the frontend and run
```bash
cd frontend
npm run dev
```

### API
You can find the docs of the Pastefy-Rest-APi here: [Docs](https://docs.pastefy.app/api/)


## Administration
If you want to give yourself the admin role, you have to log into your MySQL server and set `type` on your account to `ADMIN` in the `pastefy_users` table.

You'll find the admin panel under `https://YOUR_URL/admin`


## Extra Features

Read more here [Docs](https://docs.pastefy.app/features/index.html)

### Upload via Curl
```bash
curl -F f=@file.txt pastefy.app
```
### Asciinema support

configure: `nano ~/.config/asciinema/config`
```
[api]
url = https://pastefy.app
```

Using asciinema
```bash
asciinema rec test.cast
# ...
asciinema upload test.cast

# Authenticate via Pastefy
# Pastefy will request you to set the install-id via `echo YOUR_PASTEFY_API_KEY > ~/.config/asciinema/install-id`
asciinema auth

asciinema upload test.cast
```