# Interface glossary (`glossary`)

- Codes such as `B02` refer to entries in `glossary/site/entries.js`, which name Engine Companion's interface parts; `glossary/captures.mjs` maps each code to its source.
- In the same commit as an Engine Companion interface change, run `just glossary CODE...` for the changed parts, inspect the new pictures, and correct the text to match.
- Give every new interface part a new glossary entry and capture.
- For a removed part, delete its entry, capture, and media, and add its code to `retired`.
- Never renumber or reuse a code.
- `just glossary-check` (part of `just check`) reports entries whose source code changed since their picture was last captured.
