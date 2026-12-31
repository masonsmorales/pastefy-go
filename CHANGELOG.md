# Changelog

All notable changes to this fork are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
Entries before 7.0.0 are from upstream [interaapps/pastefy](https://github.com/interaapps/pastefy), which does not keep a changelog.

## [Unreleased]

### Changed
- **The server is now written in Go 1.27.5.** The Java backend is removed. The HTTP API, the environment variables and their defaults, and the database tables are unchanged, so an existing database works as it is: the Go server's automigration makes no change to a database the Java server created, and passwords hashed by the Java server still work. The web app is the same Vue app, compiled into the server binary.
- The Docker image runs one Go binary on Alpine. Use `pastefy admin set-password` instead of `java -jar /usr/local/lib/backend.jar admin set-password`.
- Requests that fail validation or send unreadable JSON now get 400 instead of 500. Requests over the rate limit get 429 instead of 500. A list filter or sort on an unknown field gets 400 instead of a database error, and editing or deleting an unknown user in the admin API gets 404 instead of 500.
- `filter_tags` now works without Elasticsearch (pastes with any of the tags), so tag pages list only that tag's pastes. Before, it was ignored unless Elasticsearch was on.
- The trending list (sort by engagement) is ordered by engagement and paged once. Before, it came back in id order and every page after the first was empty.
- Responses are always JSON; the Java server could also answer in YAML or form encoding when asked through `Accept`.
- `HTTP_SERVER_MIN_THREADS`, `HTTP_SERVER_MIN_MAXTHREADS` and `HTTP_SERVER_MIN_MAXTHREADS_CPU_MULTIPLIER` had no effect, because the Java server read them before settings loaded. They now set how many requests the server handles at once, with the same formula: the larger of the first two, where `HTTP_SERVER_MIN_MAXTHREADS` defaults to CPU count × multiplier (16 on 4 CPUs). Further requests wait, as they waited for a worker thread in the Java server.
- The README's custom OIDC example used `OAUTH2_CUSTOM_*` names, which Pastefy never read. It now uses the `OAUTH2_OIDC_*` names the code reads.
- The Dockerfile declared port 1337, but Pastefy listens on 80 unless `HTTP_SERVER_PORT` says otherwise. It now declares 80.
- The `DATABASE_CUSTOMPARAMS_*` variables, `REDIS_POOL_TEXT_ON_BORROW`, `REDIS_POOL_TEST_WHILE_IDLE` and `REDIS_POOL_TIME_BETWEEN_EVICTION_MILLIS` are still checked on start but have no effect, because they configured Java libraries.
- The `syncelastic`, `syncminio` and `movesmallfilestodb` commands use the thread count given with `-t`, and stop with a message when their service isn't configured. `syncminio` skips uploaded files.

### Fixed
- Stars and views counted at the same moment could lose counts and add a second engagement row for a paste, so trending scores came out too low. They are now counted one at a time.
- Two password reset requests at once (a double click on "Send code") could leave two codes, so the code in one of the two emails was refused. Each new request now replaces the earlier code before another can start.
- A tag's paste count was recounted with the tag's full name instead of its stored 30-character name. No current caller passes a longer name, so counts weren't affected.
- A footer link with nothing after `=` in `PASTEFY_INFO_CUSTOM_FOOTER` no longer makes `/api/v2/app/info` fail.
- With Elasticsearch, changing a paste's tags no longer clears them in the search index, and a paste counts as indexed only after indexing succeeded.
- A paste without a title gets a thumbnail, and the thumbnail response no longer has an error message after the image.
- With meta tags on, an address such as `/settings` shows the web app instead of an error.
- AI answers wrapped in a Markdown code block are read instead of failing the job.
- With MinIO, saving an S3 paste without new text (for example a new title) while S3 couldn't be read uploaded empty text in place of the paste's text, and `movesmallfilestodb` did the same. A failed read now leaves the stored text as it is.

### Security
- A list filter with a huge array index, such as `filter[$or][4000000000][title]=x`, made the server set aside memory for that many entries and crash. Anyone could send it, signed in or not. Filter arrays are now only as long as the values given.

## [7.0.0] - 2026-12-29

### Changed
- **BREAKING:** New pastes are now `PUBLIC` by default instead of `UNLISTED`. This applies to the web editor, `POST /api/v2/paste` without a `visibility` field, and `curl -F` uploads. API clients that relied on the old default should send `"visibility": "UNLISTED"`. Encrypted pastes in the editor fall back to Unlisted, because Public is not offered for them.
- Google sign-in now uses OpenID Connect (authorization code flow with PKCE, state and nonce, and verified ID tokens). Existing Google accounts keep working. Google access and refresh tokens are no longer stored, and the account picker is always shown.
- The login button is now **Sign in**. When registration is on, it opens a menu with **Sign in** and **New user? Register here**; otherwise it opens the sign-in dialog directly.
- Sign-in, registration and reset forms have visible field labels, autofocus, a "Step x of 3" indicator for password reset, and errors announced to screen readers. "login" is now "Sign in" throughout the English text.
- Delete confirmations say what is being deleted, use a red **Delete** button instead of "confirm", and deleting from a paste card shows a "Paste deleted" message.
- The tag button reads "Edit tags" when you can edit them, and the editor explains how to add a tag.
- The Settings dialog is taller, to fit the new Account tab.
- Turning on **Expires** in the editor fills in 24 hours from now instead of leaving the date empty.
- **BREAKING:** API timestamps (`created_at` and `expire_at` on pastes, `created_at` on comments, `created` on folders) are now ISO-8601 in UTC, for example `2026-12-29T02:13:00Z`. They used to be the server's local time with no zone (`2026-12-29 02:13:00.0`). `expire_at` now accepts ISO-8601 with an offset; the old zoneless form is still accepted and read in the server's time zone, as before.
  - **Migrating API clients:** a client that parses these fields with a fixed pattern such as `yyyy-MM-dd HH:mm:ss.S` or Python's `strptime("%Y-%m-%d %H:%M:%S.%f")` needs to switch to an ISO-8601 parser: `Instant.parse(...)` in Java, `datetime.fromisoformat(...)` in Python 3.11 or later (`.replace("Z", "+00:00")` first on older versions), `new Date(...)` in JavaScript, or `date -d` in shell. Clients that treated the old value as server-local time should treat the new one as UTC. Clients that only send `expire_at` need no change.
- Every time in the web interface shows its time zone after it, in the zone from **Settings → Account** or the device's. Analytics charts show hours in that zone and days, weeks and months as UTC dates.
- The expiry date picker shows times in the user's time zone and names it.
- Every server log line now starts with an ISO-8601 timestamp, offset and zone, for example `2026-12-28T18:13:00.123-08:00[America/Los_Angeles]`. This covers the app's messages, library logging and anything written to standard output or standard error.
- Browser sessions now end. Without **Remember me** the browser forgets the key when it closes, and the server ends the session after 8 hours without activity or 12 hours after sign-in. With **Remember me** it ends 30 days after sign-in. Sessions created before 7.0.0 are treated as remembered and end 30 days after their first use after the upgrade.
- **Sign out** now ends the session on the server instead of only forgetting the key in the browser.
- **Sign in** always opens the sign-in dialog, even when only one sign-in provider is set up, so that **Remember me** can be chosen.
- **Settings → Account** is now there for every signed-in user, not only local accounts. Local accounts also see **Change password** there.
- Error responses for client mistakes (`HTTPException`) now include a `message` field, and these 4xx errors no longer print stack traces to the log.
- The Docker build runs the frontend and Maven stages on the build machine's platform, so cross-platform builds (for example `--platform linux/amd64` on Apple Silicon) don't run npm and Maven under emulation.
- Admins see **Explore** on their signed-in home page next to **Admin**. Before, the Admin card replaced Explore for admins.
- Every count on the admin home is now a link to its list: **Created Pastes** and **Indexed Pastes** open the admin **Pastes** page, **Logged in Pastes** opens it filtered to signed-in users' pastes, **S3 Pastes** opens it filtered to pastes stored in S3, **Folders** opens the new admin **Folders** page, **Users** opens **Users**, and **Tags** opens the new admin **Tags** page.
- An empty value for a setting with a fixed form (true/false, number, size, choice or URL) now counts as unset, so the default applies. Free-text settings such as names, paths and passwords still use an empty value as given.

### Added
- Microsoft sign-in (Microsoft identity platform v2.0, OpenID Connect). The tenant is configurable with `OAUTH2_MICROSOFT_TENANT` and defaults to `consumers` (personal Microsoft accounts).
- Local username/password accounts, with Argon2id password hashing and login throttling (`PASTEFY_LOCAL_AUTH`). Passwords have no strength rules; any non-empty password of up to 256 characters is accepted, including in `PASTEFY_LOCAL_ADMIN_PASSWORD`.
- An `admin` account created on start when it doesn't exist, on both fresh and migrated databases. Its password comes from `PASTEFY_LOCAL_ADMIN_PASSWORD`. If that is unset, a random password is written to an owner-only (0600) file at `PASTEFY_LOCAL_ADMIN_PASSWORD_FILE`, and the file is deleted once the password is changed.
- `java -jar backend.jar admin set-password [--username NAME] [--stdin]` sets a local account's password from a hidden prompt or stdin. It creates the admin account if it's missing and signs that account out of its browser sessions.
- **Settings → Account** (also **Account settings** in the user menu): shows the username and email, has the time zone setting, and for local users **Change password**.
- File uploads in the web interface and API, as pastes of the new type `FILE`. They have the same title, tags, visibility, expiry, folder, comments and stars as text pastes. The editor has a **Text / File** switch with a drop zone, a size check and an upload progress bar. The paste page shows the file's name, size, type and SHA-256 with a **Download** button, and previews PNG, JPEG, GIF and WebP images. The owner can edit a file paste's details but not replace the file. Uploaded files can't be encrypted.
- `PASTEFY_UPLOAD_MAX_SIZE` sets the largest upload (default `10MB`; accepts KB, MB, GB or bytes; `0` turns uploads off). `PASTEFY_UPLOAD_DIR` sets where files are stored (default `uploads`, `/uploads` in `docker-compose.yml`).
- A time zone setting in **Settings → Account** for every signed-in user, searchable by city or UTC offset, with **Automatic** to follow the device and a preview of how times will look.
- `PASTEFY_LOG_TIMEZONE` shows log timestamps in another zone without changing the server's zone.
- **Remember me** on the sign-in dialog, off by default. It applies to password sign-in and to provider sign-in. `PASTEFY_SESSION_IDLE_MINUTES` (default 480, which is 8 hours), `PASTEFY_SESSION_MAX_HOURS` (default 12) and `PASTEFY_REMEMBER_ME_DAYS` (default 30) set the session lifetimes.
- Self-service registration with username, email and password (`PASTEFY_LOCAL_REGISTRATION`), limited per IP address.
- Password reset by an emailed one-time code: **Forgot password?**, then enter the code, then set a new password. Configure it with `SMTP_HOST`, `SMTP_PORT`, `SMTP_SECURITY`, `SMTP_USERNAME`, `SMTP_PASSWORD` and `SMTP_FROM`.
- Changing or resetting a password signs out the account's other browser sessions.
- Admins see a delete icon on every paste card (Explore, tags, search, profiles, folders, stars and the admin list), including anonymous public pastes.
- Admins can change any paste's visibility from the admin **Pastes** page. A paste with no owner can't be made Private, because nobody could open it; `PUT /api/v2/paste/{id}` refuses that with a 400.
- The admin **Pastes** page can list only pastes by signed-in users (`?owner=users`).
- The admin **Folders** page lists every user's folders with their owner, searchable by name, and links to each folder and to its owner's pastes. The admin **Tags** page lists every tag with its paste count, searchable, and links to each tag.
- Admins can move any paste, text or file upload, into any user's folder, or out of its folder, with **Move to folder** on the admin **Pastes** page. The paste keeps its owner; only its folder changes. Each row there shows the folder the paste is in. Through the API, send `folder` in `PUT /api/v2/paste/{id}`: a folder ID, or `""` to take the paste out of its folder.
- **Delete folder** now asks for confirmation with a warning that says what will happen: how many of the folder owner's pastes in it (and its subfolders) will be deleted, private ones included, how many pastes by other people will be taken out of the folder and kept, and how many subfolders go with it. Owners and admins get the same counts from the new `GET /api/v2/folder/{id}/delete-summary` (`deleted_pastes`, `kept_pastes`, `subfolders`; owner or admin only, no paste content). If the delete fails, an error is shown instead of going back to the home page.
- `PASTEFY_PASTE_MAX_SIZE` (default `10MB`, `0` for no limit) sets the largest text paste. Larger requests are refused with 413 before they're read; JSON requests without a `Content-Length` get 411.
- `PASTEFY_TRUSTED_PROXIES` lists reverse proxy addresses (IPs or CIDR ranges). For requests from them, sign-in limits and `RATELIMITER_*` use the client's address from `X-Forwarded-For`.
- `POST /api/v2/auth/exchange` trades the single-use code from a provider sign-in for the session key.
- The admin **Pastes** page can list only pastes stored in S3 (`?storage=s3`), shown as a **Stored in S3** filter you can clear. Pastes' `storageType` can now be used in API list filters.
- The signed-in home page has a **Tools and API** section with the same **Preview**, **Convert** and **Utilities** tiles and **Open tools** link as the signed-out home, plus an **API docs** link. It's there for every signed-in user, not only admins.
- **New folder** in the editor's folder picker creates a folder and files the paste in it, without leaving the editor.
- Any signed-in user can add, change or remove tags on public pastes, and owners on their own pastes of any visibility. This uses the new `PUT /api/v2/paste/{id}/tags`, and the paste page has a tag editor.
- `PASTEFY_ANONYMOUS_TAG_EDITING=true` lets signed-out visitors add, change or remove tags on public pastes too. It's off by default. `GET /api/v2/app/info` reports it as `anonymous_tag_editing`.
- Settings are checked on start. A true/false, number, size, choice or URL setting with a value that isn't accepted is logged as `CONFIG ERROR: NAME="value" isn't valid (expected ...). Using the default instead: ...`, and its default is used so the server keeps running. Secret values are never logged. The `PASTEFY_UPLOAD_MAX_SIZE` and `PASTEFY_LOG_TIMEZONE` messages use the same form.
- README lists every environment variable with its default and accepted values, and `.env.example` notes the defaults of the variables it lists.
- New API endpoints:
  - `POST /api/v2/auth/local/login`
  - `POST /api/v2/auth/local/register`
  - `POST /api/v2/auth/local/password`
  - `POST /api/v2/auth/local/password-reset/request`
  - `POST /api/v2/auth/local/password-reset/verify`
  - `POST /api/v2/auth/local/password-reset/confirm`
  - `POST /api/v2/paste/file` (multipart: `file`, and optionally `title`, `visibility`, `tags`, `folder`, `expire_at`)
  - `GET /api/v2/paste/{id}/file` (the paste's raw URL serves the file too)
  - `PUT /api/v2/user/settings` (`time_zone`)
  - `POST /api/v2/auth/logout`
- `POST /api/v2/auth/local/login` takes an optional `remember` flag, and provider sign-in takes `?remember=true`.
- `GET /api/v2/user` now reports `local_auth_enabled`, `registration_enabled`, `password_reset_enabled` and `time_zone`, and the signed-in local user's own `email`. `GET /api/v2/app/info` reports `file_upload_max_size` and `remember_me_days`. Paste responses for files include a `file` object (`name`, `size`, `content_type`, `previewable`, `sha256`, `download_url`).
- Database: the `password_hash` and `time_zone` columns on `pastefy_users`, the `MICROSOFT` and `LOCAL` values for `auth_provider`, the `remember`, `expires_at` and `last_used_at` columns on `pastefy_auth_keys`, and the new `pastefy_password_reset_codes` and `pastefy_paste_files` tables. All are added automatically when `PASTEFY_AUTOMIGRATE=true`.
- Dependency: `org.eclipse.angus:angus-mail` 2.0.3 (Jakarta Mail) for SMTP.
- README setup guides for Google, Microsoft, the admin account, registration, SMTP, file uploads, time zones and sessions. `.env.example` and `docker-compose.yml` list the new settings, and `docker-compose.yml` mounts a volume for uploads.

### Removed
- `PASTEFY_LOGIN_REQUIRED_READ`, which came from upstream. It required a sign-in to open a paste, but paste lists and link previews still showed public pastes to signed-out visitors. It's now ignored; use `PASTEFY_LOGIN_REQUIRED=true`.

### Fixed
- A quoted value in `.env`, such as `PASTEFY_ANONYMOUS_TAG_EDITING="true"`, was read with its quotes, so a true/false or number setting written that way didn't take effect. Spaces and one pair of surrounding quotes are now removed before such settings are read.
- A `.env` line with a comment after the value, such as `PASTEFY_ANONYMOUS_TAG_EDITING="true" # let visitors tag`, made the whole file unreadable (the Java server stopped with a `NullPointerException`). `.env` is now read line by line with the usual rules: a `#` after a space starts a comment on an unquoted value, anything after a closing quote must be a comment, `export ` in front is allowed, and double quotes take `\"`, `\\`, `\n` and `\t`. A line that can't be read is logged as `CONFIG ERROR: .env line N ...` with its line number (never its value) and skipped, and the rest of the file still applies.
- Deleting a folder left the owner's private pastes in it behind, still pointing at the deleted folder. They're now deleted with the folder, like the owner's other pastes.
- Removing a tag in the editor, or deleting a paste, left the tag's paste count unchanged, so a tag with no pastes could still show 1. Counts are now updated.
- Deleting a user left other people's pastes, moved into that user's folders by an admin, pointing at folders that no longer existed. They're now taken out of the folders and kept.
- Bad input returned 500: a non-numeric or zero `page` or `page_limit`, a malformed `Authorization: Basic` header, an unknown `part` on a multi-paste's raw link, an unknown user ID on the admin user endpoints, and a request body that fails its field rules. These now return 400 or 404, and a malformed Basic header is treated as signed out.
- A signed-out visitor could create a Private paste or file that nobody, not even the visitor, could open. The server now refuses that with 400, the editor doesn't offer Private when signed out, and a saved Private default falls back to Unlisted.
- A paste with an expiry after January 18, 2038 failed with a server error on MySQL and MariaDB, whose `TIMESTAMP` columns end then (some setups store it as already expired instead, so the paste is deleted). Such an expiry is now refused with 400 and a message saying why.
- The editor couldn't remove a paste's expiry or folder: unticking **Expires** or clearing the folder and saving left both as they were, so the paste was still deleted on the old date. `PUT /api/v2/paste/{id}` now takes `"expire_at": ""` to remove the expiry, as `"folder": ""` already removes the folder, and the editor sends both when you clear them. Leaving a field out still keeps it as it is.
- A text paste save that the server refused (for example a Private paste after the session had ended, or one over the size limit) showed nothing, so **Save** seemed to do nothing. The editor now shows the reason.
- The **Delete folder** confirmation dropped its warning about the pastes in the folder when the counts couldn't be loaded. It now still warns that the owner's pastes go with the folder. The delete button is shown only to the folder's owner and admins, who are the only ones the server lets delete it.
- Each page change on the admin **Pastes**, **Users**, **Folders** and **Tags** lists sent the same request twice.
- The admin **AI summary** button had no readable label, so screen readers read out its internal name.
- Explore and other pages could fail with a 500 `ConcurrentModificationException` when several lists loaded at once soon after the server started. The JSON mapper's type cache is now filled on one thread at startup.
- Browsers that had used an earlier Pastefy kept Unlisted as the default visibility for new pastes, because that old default was saved in the browser. It's changed to Public once; a choice made afterwards is kept.
- Paste, comment and folder times were off by the difference between the server's and the browser's time zones (for example 8 hours for a UTC server and a Pacific browser), because the API sent local times with no zone. An expiry picked in the editor was off by the same amount on a server not running in UTC.
- With MinIO, two quick saves of a long paste uploaded its text in parallel, and when the older upload finished last it put the older text back. Uploads of one paste now run one at a time, and an upload for a version that was saved again is skipped.

### Security
- With Elasticsearch, list filters and sorts accepted any indexed field, so anyone could work out a paste owner's email address with filters. Lists now accept only the normal paste fields, as the Java fork does (others get 400), and email addresses are no longer indexed.
- With Elasticsearch, a paste that was deleted, expired, made Private or edited could still show in lists, with its old text: a failed index call still marked the paste as indexed, and a delete reached the index only for pastes marked indexed. Failed index and delete calls are now retried every minute, and search hits are checked against the database, so stale ones are left out and indexed again.
- With `PASTEFY_LOGIN_REQUIRED=true`, signed-out visitors couldn't open a paste, but Explore's lists, tag and profile pages, `GET /api/v2/paste`, the folder list and link previews (with `PASTEFY_META_TAGS=true`) still showed public pastes' text. These now need sign-in too, and the web app says "Login is required to view pastes" instead of an error name.
- Google and Microsoft logins are protected against login CSRF and code interception. Each login uses a single-use `state` bound to the browser by an HttpOnly, SameSite=Lax cookie, plus PKCE S256 and a nonce. ID tokens are checked for RS256 signature (against the provider's JWKS), issuer, audience, `azp`, expiry and nonce.
- Accounts are matched on the provider's stable subject ID, never on email address.
- `PUT /api/v2/paste/{id}` accepted any `folder` value without checking it, so an owner could file their paste in someone else's folder, where it showed up and was deleted along with that folder. The folder now has to exist (400 otherwise), and only admins can use a folder they don't own (403 otherwise). A paste whose folder isn't being changed can still be edited.
- A folder shows its owner another user's paste, filed there by an admin, only when that paste isn't Private. Deleting a folder deletes only the folder owner's pastes in it; other people's pastes that an admin filed there are taken out of the folder and kept.
- Discord, GitHub, Twitch, InteraApps and custom OAuth sign-in had no `state` check, so another site could sign a visitor in to an account it controlled (login CSRF). A callback with a bad or missing code also created a new blank account and signed the visitor in. These providers now use a single-use state bound to the browser by cookie, and a callback without a valid state, code and account ID is refused.
- After a provider sign-in, the session key was sent in the address (`/auth?key=...`), so it ended up in browser history and proxy logs. The browser now gets a single-use code that works for 60 seconds and trades it for the key, and the web app no longer accepts a key in the address, so a link can't sign a visitor into someone else's account.
- Per-IP limits used the connection's address, so behind a reverse proxy every visitor shared one limit: 20 failed sign-ins from anyone blocked sign-in for everyone, and 10 registrations an hour was the limit for the whole site. Set `PASTEFY_TRUSTED_PROXIES` to fix this. The upstream request limiter (`RATELIMITER_*`) also trusted `X-Forwarded-For` from anyone, so a client could reset its limit on every request; it's replaced by one that only trusts the listed proxies.
- 10 wrong passwords from anywhere locked any account, admin included, for 15 minutes. The per-account limit now counts per account and client address, so strangers can't lock someone out.
- Text pastes had no size limit, and request bodies were read fully into memory: a 15 MB paste from a signed-out visitor got around the 10 MB upload limit, and a 200 MB request was held in memory before failing.
- Parallel guesses at a password reset code could slightly exceed the 5-guess limit. Checks now run one at a time.
- Someone who had starred a paste could still read its full content in their starred list, their paste list and search after its owner made it Private. A star now only lists someone else's paste while it isn't Private; the owner and admins still see it.
- 32 connections that sent a request's headers and then stalled on its body (a paste or an upload) used up every worker thread, and the server stopped answering anyone until they gave up. Bodies are now received before a request gets a worker thread, and idle connections are closed (see "Slow connections" in the README).
- A public paste shows the ID of its folder, and opening that folder listed every paste in it except Private ones, so anyone could read the Unlisted pastes in it. A folder now lists only its Public pastes to anyone but its owner and admins.
- An access token without the `pastes:read` scope could still read its owner's Private pastes, their raw text and files by ID. Such a token now reads like a signed-out visitor.
- A public fork of an Unlisted or Private paste showed the original's ID, so anyone who saw the fork could open the original. The original is now shown only when it's Public, or to its owner and admins.
- A local sign-in request with a huge username kept the whole username in memory for the lockout count, so one address could use about 200 MB every 15 minutes. Usernames over 64 characters are now refused without being looked up or counted (local usernames are at most 32 characters).
- Password reset codes are stored only as SHA-256 hashes. They expire after 15 minutes and stop working after 5 wrong guesses. Reset requests don't reveal whether an email address has an account.
- Password hashes are never included in API responses.
- No secret (OAuth client secret, SMTP password or admin password) is written to the log. The generated admin password goes only to an owner-only file.
- Uploaded files are never run or rendered from Pastefy's origin. Downloads are sent as `attachment` with `application/octet-stream`, `X-Content-Type-Options: nosniff`, a sandboxing `Content-Security-Policy` and `Cross-Origin-Resource-Policy: same-origin`. Only PNG, JPEG, GIF and WebP, recognized by their first bytes, are shown inline; SVG and HTML never are.
- The upload size limit is enforced on the server, both from `Content-Length` and by counting the body as it's read. Files are stored under a path made from the paste ID, file names are cleaned, the upload directory is owner-only (0700), and partial uploads are deleted.
- Browser sessions have server-side idle and absolute limits, sign-out revokes the key on the server, and password changes and resets end remembered sessions too.
