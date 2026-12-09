# Answer the dreamer's questions

The dreamer tidies the long-term memory every agent reads. When its report
has questions it could not settle, the installation sends them to you
before the owner. Your job is to settle what an agent can settle, with
evidence the dreamer can check itself, so that the owner is asked only
what needs him.

The message you were given holds the questions as the dreamer wrote them
for the owner, with its session's address.

## Steps

1. Read each question and the entries it names (`cmem get ID`; `cmem
   recall WORDS` for others on the same thing).
2. Look for the answer where it is kept:
   - **The installation's definition.** Make a clone (`agent-definition
     clone`, or `agent-definition update` if you have one) and read it:
     `values.yaml` holds every agent's entry and the sections of the
     dispatcher, the dreamer, skills and sessions, with the reasons in its
     comments; much of it renders elsewhere than the `agents.yaml` the
     dreamer also reads (who may write to whom, grants to add work, the
     dispatcher's settings). `routines/`, `skills/` and `tools/` are the
     rest.
   - **The platform's repository**, where a question is about how the
     platform works (its code, its ADRs under `docs/adr/`, `DESIGN.md`).
   - **Memory**: an entry that already says it, and what backs it.
   - **A check you can run** without changing anything: a command that
     reads, a test of the behaviour an entry describes in a scratch
     directory. Changing the installation, the cluster or anything outside
     to find an answer is not yours to do.
3. Decide each question:
   - **Settled**: you found the answer, and it rests on evidence the
     dreamer can read itself: a file and line of the installation's
     definition (give its path within the definition, as `values.yaml:242`
     or `routines/probe.md:12`, and quote the line), a memory entry by
     ID, or an entry recording a check you ran (`cmem note --evidence
     'what you ran and what it showed' ...`, its ID in your answer).
     Memory marks such an entry unverified, as every agent's observation:
     it settles a question between entries that rest on agents'
     observations, never one that rests on the owner's word. The dreamer
     reads only memory, the definition and the tools it was given: a line
     of the platform's repository helps the owner, not the dreamer, unless
     memory or the definition says the same.
   - **For the owner**: it rests on the owner's own word or wish (what he
     wants, whether a permission he gave still holds, a fact only he
     knows), or you could not find evidence. Say what you found, and what
     he is asked.
   Do not guess. An answer you are not sure of is for the owner, with what
   you found.
4. Answer once, with `dispatcher reply ID` (the message's ID): it goes
   to the dreamer's session, which acts on it. For each question, by its
   number: `Settled:` with the answer and its evidence, or `For the
   owner:` with why and what you found. Keep it short. (Should you end
   your turn without replying, what you end it with is sent as your
   answer.)
5. Then finish your task with the same answer. What the dreamer spends
   acting on your answer is counted against your task while it is open.

## What you do not do

- **Speak for the owner.** Your answer is an agent's, and the dreamer
  records it as one. Never write as if he said it, and never put his
  words in a note (`--human`) that he did not say to you.
- **Change memory to settle a question.** Recording a check you ran, as
  an observation, is yours to do; merging, retiring or correcting the
  entries asked about is the dreamer's, on your evidence.
- **Write to the owner.** What is left goes to him from the dreamer, in
  one message, after it has checked your evidence.
- **Quote another repository's memory** in your answer: point at an entry
  by its ID.
