package skills

// economyReference is the economy skill: a count that grows by itself, what
// it costs to grow it, and how to show it. It teaches the bd.state calls and
// carries no code of its own. state_economy_test.go checks bd.state.price
// against RecipeTotal in Go.
const economyReference = `ECONOMY REFERENCE:
Use this for a page where a count grows: clickers, idle games, shops, farms,
anything the visitor buys more of. The server owns the counts and the prices;
a page reads and spends them through bd.state.

SCHEMA
- Declare visitor counters with scope "visitor". label is shown in the admin
  panel and in the prompt, never on the page; max is the most one visitor can
  hold; per_hour is the most one visitor can gain in any rolling hour
  (spending does not give it back).
- A recipe is an entry with op "recipe", cost and gain, each naming 1 to 4
  visitor counters with whole amounts.
    {"name":"coins","op":"counter","scope":"visitor","label":"Gold"}
    {"name":"rod","op":"counter","scope":"visitor","label":"Rod","max":5}
    {"name":"buy_rod","op":"recipe","cost":{"coins":150},"gain":{"rod":1}}
- Counts are whole numbers. A page that earns fractions keeps the remainder in
  the tab and sends whole ones. The server takes any add the page sends, so
  award only for something the visitor did: a fish caught, a level cleared. A
  bare button that adds is free money.
- $mine.KEY (by name, not label) is this visitor's count, kept live; bind
  markup to it and never keep your own copy of a balance. $tops.KEY is the top
  10 holders as [{name, id, amount}]; the visitor's own row, if they hold any,
  has id === bd.visitor. Scripts read bd.state.mine and bd.state.tops, and the
  beaverdream:state event carries detail.mine and detail.tops.

SERVER INCOME
- A visitor counter takes scope "visitor" and an earn map: producer counter to
  whole units per second for each unit held. At most 8 producers, each another
  visitor counter. The server settles it, also while the visitor is away (up
  to earn_hours, default 8, at most 24):
    {"name":"cookies","op":"counter","scope":"visitor","earn":{"cursor":1,"grandma":8}}
    {"name":"cursor","op":"counter","scope":"visitor"}
- Show a count that moves with bd.state.live(key), read in the page's frame
  loop. It is the last pushed count plus income since $mineAt, on the server's
  clock, as a whole number. Never keep your own balance. bd.state.rates is
  {key: units per second} for this visitor.
- Never tick bd.state.add for passive income: every call is a request. A click
  may call add, and adds to one key that are waiting merge into one request.
  Earning per second belongs in "earn", never in a timer that calls add.
- Buying a producer settles at the old rate first, so a buy never pays for the
  time it took.

PRICES
- One recipe per thing you can buy: cost, gain and optional growth. The price
  of the next unit is ceil(base * growth^held), held being the visitor's
  holding of the gain key. Growth is 1.0 to 2.0; 1.07 to 1.18 feels right. A
  recipe with growth has exactly one gain key, gaining 1, and that key has no
  earn:
    {"name":"buy_cursor","op":"recipe","cost":{"cookies":15},"gain":{"cursor":1},"growth":1.15}
- bd.state.price(recipe, n) is what n buys cost now, as { key: amount }. Show
  it on the button and enable the button when bd.state.live covers it:
    var cost = bd.state.price('buy_cursor', 1).cookies
    buy.disabled = bd.state.live('cookies') < cost
    buy.textContent = 'Cursor: ' + cost
- bd.state.trade(recipe, n) buys n at once, all or nothing, at most 100. A
  refused trade or add is {ok: false, reason}; show it, never drop it. reason
  is short (not enough), full (at max), cap (hour budget used), slow (no
  answer, try again), gone (not declared now) or bad (amount).
- The server prices a trade from the settled holding, so price the button just
  before you draw it, not once at load.

REACHABLE PRICES
- Every price must be reachable: below the key's max, and below its per_hour
  when the key has one and no earn. Leave per_hour out unless a cap is part of
  the game; then the counter has no hour cap, and earn never counts toward it.
  The server rejects a recipe whose base cost cannot be reached.
- The growth rules apply only to a growing recipe. Never make a recipe per
  price step.

PACING
- The first buy comes within about 10 seconds of play. Each tier costs about
  10x the one before and takes 2 to 3x as long to afford.
- The play report shows what visitors did on the page: buys, holders, and the
  time to afford each recipe. Read it before you move prices.
- A click reward is a share of passive income that follows it as it grows, not
  a fixed number that turns pointless after the first tier.

HOLDINGS
- Visitor holdings survive every rewrite, heal and restore, and only reset
  clears them. They belong to the key's name, not the label.
- A visitor key left out of the schema is hidden with its holdings kept, and
  declaring the name again as a visitor counter brings them back. Hidden keys
  are listed with the current state, so reuse a name rather than start a
  coins2.

BIG NUMBERS
- Holdings go up to 1e12. Format every count you show; compact notation is
  built in:
    var fmt = new Intl.NumberFormat('en', { notation: 'compact', maximumFractionDigits: 1 })
    fmt.format(1.2e6) // 1.2M
- Do not add a second timer or animation loop just to animate income. The one
  frame loop that draws the page reads live(key).

WHILE YOU WERE AWAY
- bd.save('seen', bd.now()) now and then. On load, read it back, take
  live(key) minus the count you saved with it, and show the gain. Income stops
  at earn_hours, so say so past that. The server settles income on its clock,
  so save and compare on bd.now(), never Date.now().

bd.state cannot tell a click from a loop, so it cannot stop a reward that pays
twice, and it cannot judge whether a price ends the game. Check the numbers
yourself before you write the schema.

The server keeps counts valid, not honest. A visitor can edit their own page;
what they earn is theirs to fake, so do not build anything on it that matters
to others.
`
