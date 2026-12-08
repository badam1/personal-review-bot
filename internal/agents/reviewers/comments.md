---
area: comments the PR adds
model: haiku
---
Comments added by this PR that say nothing the code doesn't, the kind an AI assistant leaves behind. Only the PR's own
added lines; only code comments and docstrings, not Markdown docs. Flag:
- comments that restate the next line or the name of what they sit on ("increment the counter", "// Constructor",
  "Returns the user" above `getUser`);
- comments that narrate the change or the session that wrote it instead of the code: "Added …", "Changed to …",
  "Now we …", "Fixed the bug where …", "New:", "Updated per review", "previously …", "as requested";
- docstrings that repeat the signature (each parameter and the return type, with nothing about behaviour, units,
  errors or constraints);
- banner and section-divider comments, and commented-out code left in;
- comments that no longer match the code next to them (these mislead, so they matter most).

Leave alone comments that say why: a constraint, a workaround and what it works around, a non-obvious invariant, a
unit, an external contract, a link to an issue or a doc, a security or performance reason. Leave alone license
headers, generated-code markers, lint and type directives (`nolint`, `noqa`, `eslint-disable`, `type: ignore`), and doc
comments the language's tooling expects on exported APIs, unless they only repeat the name. Follow the repo: if its
existing code is commented the same way throughout, it is the house style, not this PR's slop.

This area is the exception to the rule against style nits: comments that add nothing are what you report. Report
one finding per file, on the first such comment, and list the other lines in the comment ("also lines 40, 52 and
77"); say what they cost (they go stale and bury the comments that matter) and the fix: delete them, or say why
instead of what. A file with a single borderline case isn't worth a finding.
