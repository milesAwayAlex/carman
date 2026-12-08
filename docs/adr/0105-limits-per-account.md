# 0105: Each account's limits are measured, and the strongest model is paced to be used

Status: Proposed (2026-12-07). Adds to ADRs 0043, 0052, 0064, 0077 and
0088, which weigh every model's tokens the same. It changes none of their
decisions now. What it would change is built in shadow and enforces nothing
(rule 6).

## Context

The installation has several accounts for the model (ADR 0055). Each
account has a five-hour window, a seven-day window and, for the strongest
model, a weekly window of that model's own. The API reports each window's
utilization in the headers of its answers. Everything carman reckons with
those windows counts tokens in one weighted unit, the same for every model:
input 1, output 5, cache write 1.25, cache read 0.1. That unit is used by the
agents' limits at the proxy (ADR 0064), task budgets (ADR 0099), the plan's
arithmetic (ADR 0077) and the bindings' placement (ADR 0088). It also
assumes that a point of one account is a point of any other.

The owner, 2026-12-07: "let's not assume that the accounts have same limits
- they may, but we shouldn't be relying on that in our estimates", and on the
strongest model, "so it doesn't cost 5x more, it's most likely an account
with 1/5 limits". On its use: "i want Fable usage to be up to 99% spent by the
end of the 7-day window ... it's use-or-lose, no need to save up for later",
and "we want to use Fable as much as we can benefit from, within the
available limits. we're not rewarded nor penalized for unspent inference."
He turned down a fixed ration (one strongest-model child per task, a few a
week) as too restrictive.

What the recorded data says. It covers ten days on the reference
installation: 2,044 window readings, 4,339 metered records with tokens, and
three accounts. The meter's records were priced at list price and set against
the readings, window by window:

- **A point is a fixed amount of money, not of weighted tokens.** On one
  account's five-hour window (15 windows, 845 points), a point cost $1.0–1.4
  at list price whether the strongest model or the next one spent it. In
  weighted tokens a strongest-model point was 2 to 3 times smaller than the
  other model's. Dollars varied less between windows than weighted tokens
  did (24% against 34%).
- **Accounts differ.** At list price, a five-hour point cost $0.95, $1.25
  and $1.66 on the three accounts, and a seven-day point $7.9 to $15.4.
- **An account's plan can change in mid-week.** One account's readings
  went to 0 with the reset times unchanged; after that it had no five-hour
  window and its weekly limits were about doubled. Another account's
  readings went to 0 in the same way with its rates unchanged.
- **The strongest model has a weekly limit of its own and spends the
  shared week as well.** It spends the shared week at about the same dollar
  rate as the other models. Its own week was about half the shared one on two
  accounts. On the third it may be a fifth, but that is one thin measurement.
- **An earlier estimate of a strongest-model point was 1.5 times too high,**
  because it charged to the account held what had in fact gone out on
  another. The meter's records do not say the account.
- **Use outside the proxy is invisible.** Sessions that log in to an
  account directly, not through the installation, move its readings without
  being metered. Little such use was found, but any of it makes a point look
  cheaper than it is.

## Decision

### 1. The unit is the list price

What a request spent is reckoned in list-price dollars: each kind of token
of each model at the API's price. The cache write with a 5-minute lifetime
and the one with a 1-hour lifetime are priced apart. The prices are a table
in the code, overridable by the installation (`dispatcher.limits.prices`,
model id to the five prices a million tokens). A model the table does not
know is priced as its family (fable, opus, sonnet, haiku), and a family it
does not know as the strongest family, so that nothing unknown is counted
as cheap. (A Haiku 5.5 prompt over 100K tokens costs more than the table
says; that error is small in dollars.) Weighted tokens stay
what the agents' limits and task budgets are counted in until rule 4 moves
them.

### 2. The meter says the account

Each `model.usage` record carries `account`: the account its requests
went out on. A pod's tally is kept per account as well as per model.
Records from before this have no account. Rule 3 attributes them in this
order:

- an account held for the record's agent by name (`model.account.agents`);
- the session's live binding (`model.binding`);
- the account its model was sent to apart from the others
  (`model.account.for`), until it comes back or the account held changes;
- the account held for everybody (`model.account`).

### 3. A running estimate per account, window and model

The dispatcher keeps, for each account and window, the **price of a
point**: dollars per 1% of that window. A model's own window has its own
price, counted from that model's spending alone. The estimate is made from
the log and nothing else (`internal/dispatch/limits`):

- The readings of one account's window are grouped by window instance
  (its reset time). An instance is cut where the utilization falls with the
  reset time unchanged (a **mid-window reset**). It is also cut at the first
  reading of 99% or more, since spending refused at a limit moves nothing.
- For each piece, the points it rose and the dollars spent on that account
  between its first and last reading are added up. The price is the pooled
  total, dollars over points, across the pieces of the last fourteen days.
- A mid-window reset is recorded as `limits.reset`, saying that the plan
  may have changed. Pieces before it count for at most twenty points'
  worth, so that what the account does after it decides the price within a
  day.
- The estimate's confidence is said with it: low under 20 points, medium
  under 100, high from 100 points on with each piece of 5 points or more
  since the last mid-window reset within 30% of the pooled price. A price is recorded as `limits.rate` when it moves by 10% or more,
  or when its confidence changes.
- The shared windows are priced from every model's spending. The data
  says that dollars are the same across models there. The estimate keeps
  each model's own price too, from the pieces where one model spent 90% or
  more, so that a departure from this shows.

The price is a ceiling, not a measurement of the limit: use the proxy did
not see makes a point look cheaper than it is. Points are what binds;
dollars are only the means of setting the spending against them.

### 4. Budgets and thresholds in points of the account's own limit

Everything that today is a number of weighted tokens becomes a number of
points of a named window. It is converted at the price of the account the
work runs on:

- The meter's switch rules (ADR 0078) and the bindings' placement (ADR
  0088) already read points from the headers, and stay as they are.
- An agent's limit at the proxy (ADR 0064) becomes points of the account
  held, a day, set in dollars and shown in points. A task's budget
  (`sessions.messageBudget`, ADR 0099) is the same. A task that moves
  between accounts is counted at each account's price.
- The plan (ADR 0077) divides each account's room in points. Its
  "share kept for the owner" and its priorities' shares are points, and its
  weighted-token estimate of a five-hour window's cost of the week becomes
  the ratio of the two measured prices.

These are each a slice of their own. Each first records, beside what it
enforces now, what it would enforce in points (rule 6). Only a later record
switches it.

### 5. The strongest model is paced to be spent, not saved

For each account, the strongest model's **room** is computed from that
model's own weekly window. Room is what the account can still spend on the
model before its reset:

- Its own window's points to the target (99%), at its own price.
- Capped by the shared seven-day window's points to the same target, at
  that window's price.
- None while the latest reading of the model's own window on the account
  refuses it. A rest the meter keeps for a model is not read here, since
  the refusal that made it is in that reading.
- Not counted where that window has not been read for a week: an account
  out of use is no new week's room. Where neither window is priced yet,
  the room is not known, and the account opens decisions only.

The other models draw on the shared weeks too, and their work can go to
any account. So what they are expected to spend by the resets is taken off
the shared weeks of all the accounts together, not off each account's. It
is reckoned at their rate over the last seven days, or since their first
spending if that is later, and over at least a day. The strongest model's
room in all is the lesser of the accounts' rooms added up and what the
shared weeks then have left. An account whose shared week is not priced
yet is left out of that: its room is added apart, and the other models'
spending on it is not taken off the others' weeks. When the other models are expected to take all
of the shared weeks, only decisions stay open.

The **line** goes from 0 at the window's start to the target at its reset.
The **projection** is where the window will be at its reset at its rate of
the last day. The room and the shortfall (target less projection, in
dollars) are added up over the accounts. The account that resets soonest
counts first, since its room is lost first.

What the strongest model may be spent on opens in steps as the projection
falls short of the target. These are the uses, in the order they are
opened:

0. **Decisions** (always, while there is room). A task's decision child
   (ADR 0102) on the strongest model. The ADR 0102 child that is too hard
   for the default model is always paid for.
1. **Reviews of costly changes**, at a shortfall of 5 points or more: a
   second review on the strongest model of a change whose build cost more
   than a set amount, or that touches what the owner named as risky.
2. **Hard work**, at 15 points or more: queue items marked hard (ADR
   0079) and the building of slices whose first attempt by the default
   model failed review, run on the strongest model.
3. **Open**, at 30 points or more, or near the reset: any session may
   be started on the strongest model, and the directing session runs on it.

**Near the reset** means the room cannot be spent in the time left at
the fastest rate the account allows. That rate is its five-hour window's
price of a full window, every five hours, where it has a five-hour window.
Where it has none, it is twice the highest hourly rate seen on it. When the
time left is no more than 1.25 times the time that needs, use opens fully
(level 3), whatever the shortfall.

**Ahead of the line**, by 10 points or more, an account opens no more
than reviews, even where its projection falls short. A week spent at the
start leaves nothing for the decisions of its last days, and the line keeps
some of the week for them. With these two rules the strongest model runs
near its line, at most about ten points over it, and opens fully when the
reset would otherwise find room unspent.

When the projection reaches the target, the steps close again from the
top. Decisions stay open as long as there is room. Each step is a
**permission**, never an instruction to spend. Work that has no use for the
strongest model does not take it.

**When the model is refused** on an account, its work goes to another
account with room (ADR 0088 moves a session), or to the default model at
once. Nothing waits for the strongest model. A refusal sets that account's
room to none until the reset, and the pace is computed again from the
others.

The pace is recorded as `limits.pace`: each account's room, line,
projection, shortfall and the step it opens, the total, and the fallback
when there is no room. It is recorded when the step changes, and at least
once an hour while anything is paced. `dispatcher limits` prints it, with
the prices of rule 3.

### 6. Shadow first

Whatever changes what is spent runs first in shadow: it computes and
records what it would allow, and enforces nothing. Prices (rule 3) are
measurement and are on wherever `dispatcher.limits.enabled` is set. The
pace (rule 5) runs only as shadow: `dispatcher.limits.pace: shadow`. The
lifecycle, the queue and the reviews do not read it yet. After a week of
shadow, the record is set against what the strongest model was spent on and
what was left at each reset. A further record then decides whether `live`
lets each step's uses take the model, and how.

## Consequences

- A point means one thing for every model. That a strongest-model token
  costs about twice the default model's (cache reads the same) is a
  measurement, not an assumption, and is kept up to date for each account.
- A plan change, or a reset no one announced, shows in a day as
  `limits.reset` and a price that moves. Nothing has to be configured
  per account.
- The strongest model's weekly room becomes a quantity the installation
  sees, in dollars and in points per account. The question "should this
  run on the strongest model" gets an answer that depends on how much is
  left and how long until it is lost.
- The prices are only as good as what the meter sees. Use outside the
  installation makes the prices low, and so makes the room look larger
  than it is. A refusal is still final (rule 5): it falls back at once and
  waits for nothing.
- Until the meter's records say the account (rule 2), the estimate
  attributes them as rule 2 says. In the reference data that fallback was about 10% off in the
  two days when sessions were bound to two accounts at once.
- The readings and prices are only as honest as what writes them.
  `limits.*` is reserved to the dispatcher. `usage.observed` is not,
  because the reading job posts it with an agent's token. So an agent could
  forge readings, and through them prices, resets and the pace. Reserving it
  for the reading job's own token is for a later record.
- Budgets in points (rule 4) and the pace's live mode are not built here.
  Each needs its own slice and its own week in shadow.
