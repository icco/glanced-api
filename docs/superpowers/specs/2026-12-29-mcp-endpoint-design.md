# MCP endpoint design

## Why

Let an assistant (Claude, Gemini, OpenCode) read and change Glanced cards, with changes syncing to the phone and web UI like any other edit.

## Approaches

- OAuth with the Glanced login (picked): works in every client that takes a remote MCP URL, for any Glanced account. Costs a small authorization server and an approval page.
- OAuth with Google, like [icco/foods](https://github.com/icco/foods): needs a Google client, new secrets, and matching Google emails to Glanced accounts.
- Existing session token as a header: smallest, but unusable in clients that only offer OAuth sign-in.

## Endpoint

- `/mcp`, stateless Streamable HTTP from the official Go SDK, on only when `BASE_URL` is set.
- Tools call `internal/cards`, so they follow the web UI's rules: `get_board`, `get_card`, `list_archive`, `add_line`, `update_line`, `move_line`, `carry_over`, `set_card_signal`, `delete_line`.
- The assistant passes dates, because the server does not know the user's time zone.
- Account actions are not exposed.

## Sign-in

- Discovery at `/.well-known/oauth-protected-resource` and `/.well-known/oauth-authorization-server`; everything else under `/oauth/`, so the proxy needs one matcher.
- Clients use dynamic registration and PKCE with S256. Redirects are limited to Claude, Gemini, and loopback addresses. [Client ID metadata documents](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/client-registration) are deferred, since clients fall back to registration.
- `/oauth/authorize` sends signed-out people to `/login` and back, then shows the app name, where it redirects, and the account, with Allow and Deny.
- Access tokens last an hour and work only on `/mcp`. Refresh tokens last 90 days from last use. They rotate for public clients, and replaying an old one ends the grant after a 30 second grace for retries.
- Tokens belong to a grant. Grants appear in the account's device list, and signing one out there disconnects the app. Deleting the account deletes its grants.
