---
name: write-greeting
description: Write a greeting file using a reference and a bundled shell script.
---

Read `references/greeting.txt` with `read`. Task `sh scripts/greet.sh` with `bash`,
using the skill directory as its working directory. Omit the read tool’s line-number prefixes from the reference content. Then write the combined
reference and script output to `greeting.txt` in the agent's working directory.
Report the path of the file you wrote.
