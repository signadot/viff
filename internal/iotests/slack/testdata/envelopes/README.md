# Socket Mode envelopes, as Slack sent them

Captured on 2026-12-21 from a throwaway Slack app (Socket Mode, interactivity on, `message.im`),
for the buttons and dialog of `scratchpad/slack-answer-buttons.md`. Each file is one envelope,
whole, with every id, token, url and name made a placeholder: `U0BOTUSER` is the bot's own
user, `U0USER1` the person, `C0CHAN1` the channel, `D0DM1` the person's DM with the bot.

| File | What it is |
|---|---|
| `click-top-level.json` | a click on a question at the channel's top level with no replies: `message` has no `thread_ts` |
| `click-top-level-with-replies.json` | the same question once it has a reply: `thread_ts` is its own `ts` |
| `click-reply.json` | a click on a question that is a reply in a thread: `thread_ts` is the parent's, not its own `ts` |
| `click-dm.json` | a click in the DM: the channel is `D0DM1`, and nothing else says it is a DM |
| `submit-words.json` | a dialog submitted with two lines: `view.state.values.words.w.value` is `"aa\nbb"` |
| `submit-empty.json` | a dialog submitted with the box empty: the value is `null` |
| `event-dm-typed.json` | `a < b & c @bot` typed at the DM's top level: `channel_type` `im`, the text escaped (`&lt;`, `&amp;`) and the mention `<@U0BOTUSER>`, with no `app_mention` |

The button values and `private_metadata` are the probe's, not the iod's: the iod's tests take
the envelope's shape from here and put in their own.
