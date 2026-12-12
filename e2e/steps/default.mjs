// Transport-only step. The gate selects this file only when E2E_PROBE_KEY
// names a declared, non-latest journal key on the published page.
//
// It appends one small {gate: token} row and waits for the other page's feed
// to hold it. That proves the server write and the live push. It does not
// prove that the world renders another visitor's action, so the gate labels
// the run transport only and refuses this step for a latest feed.
export const name = 'journal transport probe'

export async function setup() {}

export async function act(page, ctx, token) {
  const row = await ctx.probeAppend(page, token)
  return { token, id: row.id }
}

export async function seen(page, ctx, token, result) {
  return ctx.probeSeen(page, result.token)
}
