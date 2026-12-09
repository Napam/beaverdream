# Accounts, sessions and auth internals

The rules behind sign-in, sessions, the admin identity, CSRF, API tokens, the
play handoff and invites. The user-facing side is in [admin.md](admin.md) and
[worlds.md](worlds.md); cookie names, TTLs and secure cookie mode are in
[configuration.md](configuration.md#public-urls). Code: `lib/registry` and
`cmd/serve/handlers/auth.go`, `login.go`, `handoff.go`, `account.go`,
`app_admin_accounts.go`.

## Identities

Identity is an account in the registry: one `identities` row and one or more
`logins` rows. A password login stores the username as `external_id` and an
argon2id hash as `secret_hash`. Display names are separate, not unique. Posts,
holdings and journal rows key on `identities.id`; `publicVisitor` is that id
itself. The old visitor and name cookies are gone, and the server ignores any
author field in model markup.

## Sessions

- The app cookie and the play cookie have different names, both HttpOnly,
  SameSite=Lax and host-only. An app session lasts `APP_SESSION_TTL` (7 days).
  A play session lasts `PLAY_SESSION_TTL`, which is 0 by default and means no
  expiry.
- Every check reads the registry, then refuses a revoked or expired session or
  a disabled identity.
- An app cookie never authorizes a play route and a play cookie never
  authorizes an app route. Play sessions are minted by the handoff, not by
  login.
- Revoking an identity revokes its sessions and cancels its open streams
  through every loaded world's hub, not just one. Revoking one session affects
  one browser.
- In secure cookie mode the play page cannot write or shadow the app cookie.
  LAN, one host over plain HTTP, keeps the plain names and has no such
  boundary.

## Play handoff

- Pressing enter is an app POST with CSRF to `POST /worlds/{slug}/play`, the
  only route that mints a code. It mints a one-time code bound to the identity
  and the world, valid for `HANDOFF_TTL`.
- The play port exchanges the code for a play session, redirects to
  `/worlds/{slug}`, and drops the code from the URL. The code is single-use.
- Without a play session, a play request gets the gate page and
  `/worlds/{slug}/live` answers 204 so Datastar stops retrying.

## The admin identity

- Admin is an identity with the `ADMIN` role, on the app port; its username is
  `admin` and its identity id is all zeroes. An admin can make or remove
  another admin from `/admin/accounts`, but the zero id cannot be disabled or
  demoted.
- `/admin` is the world list, `/admin/accounts` and `/admin/invites` hold the
  accounts and invites, and `/admin/worlds/{slug}/...` one world's changesets,
  site and data. The play port serves no admin route. There is no
  `ADMIN_PORT`, no `ADMIN_URL` redirect, and no separate admin origin.
- The app refuses framing (`frame-ancestors 'none'` or
  `X-Frame-Options: DENY`) and sends `Cross-Origin-Opener-Policy: same-origin`,
  so a play page cannot frame it or keep a window-opener reference.
- `ADMIN_PASSWORD` is the bootstrap, not a login cookie. On every start the
  server writes an argon2id hash of it into the admin identity's password
  login, clears `disabled_at`, grants `ADMIN` when missing, moves an older
  random-id admin onto the zero id, and revokes the admin's sessions when the
  password changed. Compare by verifying the password, not by comparing argon2
  hashes. Empty generates a password and logs it. The UI does not change the
  system admin login.

## Passwords

- An admin can issue a one-time password reset link for an enabled account.
  The link is stored as a hash, valid for one hour, and replaced when another
  is issued. Redeeming it updates the password login, revokes every session,
  deletes the identity's handoffs, and closes its streams. The system admin is
  never resettable; use `ADMIN_PASSWORD` and a restart.
- An account can change its password from `/account` with the current
  password. The change keeps the current app session, revokes every other app,
  play and API session, deletes handoffs and outstanding reset links, and
  closes the revoked sessions' streams. The system admin uses `ADMIN_PASSWORD`
  and a restart.
- Password hashing stays outside the write lock; the transaction rechecks the
  app session and the verified hash before writing.

## CSRF

Every state-changing app POST that authenticates by cookie needs the `csrf`
form field, derived with an HMAC from the session and compared in constant
time. The panel renders it into every action form, and the live stream renders
it into fragments that carry forms (undo, heal, restore). A request
authenticated by an API bearer token skips the check, because a script cannot
attach an ambient cookie.

Never add an `Origin` or `Sec-Fetch-*` check: `Referrer-Policy: no-referrer`
makes browsers report `Origin: null`, and plain HTTP on a LAN address sends no
fetch metadata at all.

## API tokens

An API token is an admin identity's `sessions` row with `scope = 'api'`, about
32 random bytes, stored as a hash and shown once. It is revocable in one
update. Send it only as `Authorization: Bearer <token>`, never as a query
parameter or a form field. It works on the app port and is refused on the play
port. There is no `X-Admin-Token` and no password-as-token.

## Invite redemption

Invite redemption is one transaction whose first statement is the conditional
`UPDATE invites SET uses = uses + 1 ...`; exactly one affected row is required.
Then insert the identity, its password login and the first app session. A
taken username rolls the use back with it. Failures show one message whether
the code is unknown, expired, used up or revoked. `GET` never spends a use.
Revoking an invite stops future redemptions only.

## Limits

There is no email, no login or HTTP rate limit and no audit log; the only
limits are the per-visitor cooldown on state writes, plus the journal burst
allowance. Regular application logs only. A post is never throttled (see
[model-loop.md](model-loop.md#queue-and-worker)).
