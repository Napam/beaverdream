# Worlds, accounts and invites

One beaverdream instance holds many worlds. Each world starts as a plain page
with a post form, and a model rewrites its site. The app port owns accounts
and the lobby; the play port serves the worlds.

## First start

1. Start the server with `task dev` or `task build.docker.run`.
2. Open the app port, `http://localhost:6930`.
3. The log prints the generated admin password unless `ADMIN_PASSWORD` is set.
   Sign in as `admin` with that password.
4. Open a world, or create the first one from the lobby. The name uses
   lowercase letters, digits and dashes.
5. Create an invite on the admin invite page. Copy the link and send it to the
   people you want on the instance.

Any signed-in account can create worlds while an admin keeps creation open.
Only admins create invites or manage worlds. To keep the same admin password
across restarts, set `ADMIN_PASSWORD` in `.env`.

## Accounts

- Redeeming an invite creates an account. The person picks a username and a
  password.
- Usernames are the login name. Display names are separate, not unique, and can
  be changed without touching the login.
- Change a password from `/account` with the current password. The current app
  session stays signed in; every other app, play and API session is revoked.
  Worlds open in this browser stop updating; return to the lobby and press
  enter again. The system admin uses `ADMIN_PASSWORD` and a restart instead.
- There is no email recovery. Ask an admin for a one-time password reset link
  when the current password is forgotten.
- The admin can play like anyone else. Admin turns never count toward a token
  budget.

## Invites

- An invite has a maximum number of uses and an optional label. The registry
  also supports an expiry, but the admin page does not set one yet.
- The invite list keeps each open invite's link so it can be copied again. The
  server stores the code next to its hash and looks it up by hash. Invites made
  before codes were kept show no link.
- Opening the link shows a form. Only the form's POST uses a use, so a link
  preview or a prefetch cannot spend one.
- Expired, revoked, unknown and used-up codes all show the same failure.
- Revoking an invite stops future redemptions. It does not disable accounts
  that already used it. Revoke the identity instead.

## Worlds

- The lobby's new world button sits next to the greeting. It is a native
  `<details>` panel that opens the create form above the search, with no
  script. It renders open when a refused create comes back with its error and
  typed name, and on an empty lobby. Members get no button while creation is
  closed to them; admins keep it. Every new world is shared
  with every signed-in account. Creation records the creator; the admin list
  shows their display name and username. Creators cannot rename, reset, heal,
  delete or send model instructions: those actions stay admin-only.
- Every signed-in account can upvote a world once and take the vote back.
  Votes go with the world and with the account.
- The lobby card shows the world's creator, votes, post count, players on its
  page now (a green dot, only when someone is there) and how long ago it was
  last active (the later of the last post and the last turn). An admin also
  sees the page size as a thin bar along the card's bottom edge. A search
  matches the world name and the creator's display name or username, ignoring
  case. The sort is recently active (the default), most upvoted, newest, name,
  most online or most posts, with the name breaking ties. The list updates as
  the reader types (after a short pause) or changes the sort, and the address
  bar follows, so a reload or a shared link shows the same list. Without
  script the search button submits the form. Any signed-in account can read
  a world's creator name; a creator who is disabled or gone shows a fallback.
- The registry caches each world's post count and newest post time for the
  lobby (`world_post_stats`). Each post, including an admin instruction stored
  as a post, recounts the world's posts in the background, after the post
  answers. The recount has its own time limit, so a client that leaves does
  not cancel it, and one world's recounts run in order. Replies are not
  counted. After a reset the lobby's health is rewritten from the world file
  (newest page, last turn, no alerts) and the counts go to zero, so the
  reset world ranks as never played. The file is read inside the registry
  write, so a turn that lands after the reset keeps its health however late
  the rewrite runs. A recount lost to a crash or a failed registry write is
  repaired on the next start, which recounts every ready world from its file
  (about 35 ms for 50 worlds).
- Creation starts open. An admin can close it from `/admin`; the setting
  survives a restart. Closing hides the member form and refuses their creates,
  but existing worlds stay playable and admins can always create.
- Each world is one SQLite file under `WORLDS_DIR`, named by its random id.
  The slug is only a label in the registry, so renaming or reusing a slug never
  touches a path.
- The play URL is `/worlds/{slug}`. The app shows an enter button that hands the
  browser to the play port with a one-time code.
- Deleting a world closes its database, cancels its turn, removes its file and
  then removes the registry row. A crash halfway is finished on the next start.
- Reset in the admin panel clears one world file. It keeps the registry, so
  accounts, invites and other worlds survive. Reset deletes the world's posts,
  turns, notes, room summaries, shared state, holdings, state ops and journal
  rows, and cancels a running turn or compaction summary in flight.
- Back up with `VACUUM INTO` or the SQLite backup API. Copying a live `.db`
  file can miss recent writes that still sit in the WAL.

## Budgets

Two daily budgets are charged in model tokens, per UTC day:

- `DAILY_TOKENS_IDENTITY`, one identity across every world.
- `DAILY_TOKENS_GLOBAL`, every identity on the instance.

The defaults are 1,000,000 and 5,000,000. `0` means unlimited. All
provider-reported usage counts, including stalled and failed rounds. A post
over budget is refused with a `429` and is not stored, so nobody sees a post
that will never get an answer. A batch written by several identities splits
its tokens evenly among them; the global budget takes the whole amount. A turn
already running finishes.

## Public deployments

Public play needs care:

- For public play, put the app and the play page on subdomains of one
  registrable domain over HTTPS. Set `APP_URL` and `PLAY_URL` to those origins.
  Ports on one host are not an origin boundary; that is accepted for LAN-only
  play.
- Keep the app behind HTTPS. Page scripts run with the play session and must
  never reach the app origin's HTML.
- Keep `ADMIN_PASSWORD` set and strong. A restart restores the zero-id
  system admin with that password even if its role or state was changed
  outside the app.
- Set both daily budgets to values you can afford. There is no login or HTTP
  rate limit, no email and no audit log in this version; the only limits are
  the write cooldowns on state and posts, plus the journal burst allowance.
- Back up the registry and every world file on a schedule.
