package skills

// economyReference is the economy skill: a count that grows by itself, what
// it costs to grow it, and how to show it. The model reads it with
// load_skill. The script block is run by economy_test.go, which checks the
// price sums against RecipeTotal in Go, the number formatter and the pacing
// check; change both together.
const economyReference = `ECONOMY REFERENCE:
Use this for a page where a count grows: clickers, idle games, shops, farms,
anything the visitor buys more of. This core is tested. Reuse helpers already
on the page, or copy the functions you need with their dependencies intact.

PASSIVE INCOME
- Declare the counter with scope "visitor" and an earn map: producer counter
  to whole units per second for each producer held. Income is the sum of
  producers times their rates. The server settles it, also while the visitor
  is away (up to earn_hours, default 8, at most 24).
- Show the count with bd.state.live(key) inside a requestAnimationFrame loop.
  It adds the income since the last push to the last count the server sent.
- Never tick bd.state.add for passive income: every call is a request. A click
  may call add; calls to one key merge, so a fast clicker sends few requests.
- Buying a producer settles at the old rate first, so a buy never pays out
  back time.

PRICES
- One recipe per thing you can buy: cost, gain and growth. The price of the
  next unit is ceil(base * growth^held), held being the visitor's holding of
  the gain key. Growth is 1.0 to 2.0; 1.07 to 1.18 feels right. Exactly one gain key.
- bd.state.price(recipe, n) is what n buys cost now, as { key: amount }. Show
  it on the button. bd.state.trade(recipe, n) buys n at once, all or nothing,
  at most 100. A refused trade or add (ok false) is shown to the visitor with
  its reason, never dropped.
- The page's own price(base, growth, held, n) below gives the same sums for
  planning.

PACING
- The first buy comes within about 10 seconds of play. Each tier costs about 10x
  the one before and takes 2 to 3x as long to afford.
- Every price must be reachable: below the key's max, and below its per_hour
  when the key has one and no earn. Leave per_hour out to set no hour cap; earn
  never counts toward it. The server rejects a recipe whose base cost cannot
  be reached. Run pace(schema, income) on the schema you are about to write.
- A click reward is a share of passive income that follows it as it grows,
  not a fixed number that turns pointless after the first tier.

BIG NUMBERS
- Holdings go up to 1e12. fmt(1.2e6) is 1.2M, then K, M, B, T, and a
  scientific form beyond. Format every count you show.

WHILE YOU WERE AWAY
- bd.save('seen', bd.now()) now and then. On load, read it back, take
  live(key) minus the count you saved with it, and show the gain. Income
  stops at earn_hours, so say so past that. The server settles income on its
  clock, so save and compare on bd.now(), never Date.now().

The server keeps counts valid, not honest. A visitor can edit their own page;
what they earn is theirs to fake, so do not build anything on it that
matters to others.

<script>
var economy = (function () {
  var MAX = 1e12

  // price is what n buys cost from held: the sum of ceil(base * growth^i),
  // each clamped to 1e12, the same as RecipeTotal on the server.
  function price(base, growth, held, n) {
    var total = 0
    for (var i = 0; i < n && total < MAX; i++) {
      var p
      if (base <= 0) p = 0
      else if (!(growth > 1) || held + i <= 0) p = Math.min(base, MAX)
      else {
        p = Math.ceil(base * Math.pow(growth, held + i))
        if (isNaN(p) || p >= MAX) p = MAX
      }
      total += p
    }
    return Math.min(total, MAX)
  }

  // fmt writes a count short: 999, 1.2K, 3.4M, 5.6B, 7.8T, then 1.2e15.
  function fmt(n) {
    n = Math.floor(Number(n) || 0)
    var sign = n < 0 ? '-' : ''
    n = Math.abs(n)
    if (n < 1000) return sign + n
    if (n >= 1e15) return sign + n.toExponential(1).replace('+', '')
    var units = ['K', 'M', 'B', 'T']
    var i = Math.min(Math.floor(Math.log10(n) / 3), 4) - 1
    var v = Math.floor(n / Math.pow(1000, i + 1) * 10) / 10
    return sign + String(v) + units[i]
  }

  // pace reads a state schema and income, { key: units per second }, and says
  // for each recipe how many seconds the first buy takes (Infinity with no
  // income) and what is wrong with it: a cost above the key's max, or above
  // its per_hour when the key has no earn.
  function pace(schema, income) {
    var out = {}
    Object.keys(schema).forEach(function (name) {
      var r = schema[name]
      if (r.op !== 'recipe') return
      var seconds = 0, warnings = []
      Object.keys(r.cost || {}).forEach(function (key) {
        var k = schema[key] || {}
        var need = r.cost[key]
        var rate = Number((income || {})[key]) || 0
        seconds = Math.max(seconds, need <= 0 ? 0 : rate > 0 ? need / rate : Infinity)
        if (k.max && need > k.max) warnings.push(key + ': cost ' + need + ' is above max ' + k.max)
        if (k.per_hour && !k.earn && need > k.per_hour) warnings.push(key + ': cost ' + need + ' is above per_hour ' + k.per_hour)
      })
      out[name] = { seconds: seconds, warnings: warnings }
    })
    return out
  }

  return { price: price, fmt: fmt, pace: pace }
})()
</script>
`
