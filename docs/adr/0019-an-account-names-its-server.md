# ADR-0019: An account names its server, and everything follows the account

**Status:** Accepted (2027-01-01). The desktop's side is its ADR-0033; the
contract between a self-hosted server and its clients is
`docs/client-contract.md` in `tryatlas/community` (A1–A9 below).

## Context

The Atlas server can be self-hosted (the community edition). It serves every
service from one address. The CLI knew only the hosts of Atlas Cloud, each
with its own override, and a stored credential with nothing saying whose it
was. The CLI and the desktop app share one session file and one project
folder. An app that signs in to a self-hosted server makes both of these
things that the CLI could send to the wrong place.

## Decision

1. **A credential is a token and its server, read together.** `auth.Account`
   is one read of the session file: the server, the organisations, and a token
   source that stays with that server. Nothing reads a token from one place
   and an address from another. Work begun under one account never goes out
   under the next, and a background drain asks who is signed in before every
   pass. The `ATLAS_*_URL` overrides are Atlas Cloud's only.
2. **The session file has two shapes** (A5). A self-hosted one has a `server`
   block and no `sessionToken`, so a CLI from before this reads it as signed
   out. Both, neither or an unusable address is signed out too, and the file
   is left alone. A `401` clears the file only when it still holds the
   credential that was refused.
3. **`login --server <address>`** signs in to a self-hosted server; plain
   `login` is always Atlas Cloud. The address is checked first, with no
   credential (A3). Plain `http` is accepted on a private network, after a
   warning and a yes (`--allow-http` without a terminal).
4. **One account, and the CLI never swaps it.** A sign-in that would replace
   an account on another server is refused, and says to switch in the app or
   to log out first. The app keeps the other accounts in a file of its own,
   which the CLI does not read.
5. **A Project's record goes only where it was bound** (A6).
   `.atlas/server.json` names the server; `store.MaySend` is asked before
   anything goes out. Otherwise the Project is parked: nothing is sent, no row
   changes state, and `status` says why. Binding writes the record first, then
   the binding. A new destination is sent everything.
6. **What a server lacks is not asked for.** Without `sync` there is no cloud
   binding, and without `groups` no group calls.
7. **Memory extraction is off on a self-hosted account** for now. It went to
   Atlas Cloud's gateway with whatever token was there. A self-hosted server
   has a gateway of its own (`{server}/ai/v1`, feature `models`), so turning
   this on later is work in the CLI alone.

## Consequences

- This replaces the rule "no on-disk override of the sign-in host, because a
  file that redirects sign-in is a phishing foothold". What it protects still
  holds: no file changes where the next sign-in goes. An address is stored
  only inside the credential that a person's own sign-in there made.
- Organisations that are not known yet mean wait, not yes, on Atlas Cloud too.
  `capture sync` and the listener ask for them; a hook does not.
- An older CLI ignores `server.json`. One that is signed in to Atlas Cloud can
  still send a self-hosted Project there, where the server refuses an
  organisation it does not know. `atlas-cli update` restarts every background
  listener on the new binary for that reason, and says so when one did not
  start again; a foreground `atlas-cli serve` is its owner's to restart.
