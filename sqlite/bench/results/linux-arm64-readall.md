
### 1 connection(s), 1M rows each

Each process's best time of 5 runs, and its peak memory: the best of 5 processes, with the worst in parentheses.

| | Time (ms) | Peak memory (MiB) |
| --- | --- | --- |
| C: read the rows, and keep nothing | 38 (39) | 15 (15) |
| zigo: `Step`, and keep nothing | 49 (50) | 15 (15) |
| C: copy the strings, and keep the rows | 52 (53) | 65 (65) |
| zigo: `Step`, and `append` to a `[]User` | 80 (87) | 275 (293) |
| zigo: `Collect` into a `[]User` | 71 (72) | 203 (251) |
| zigo: `Table`, then read every row | 54 (55) | 40 (40) |

### 8 connection(s), 1M rows each

Each process's best time of 5 runs, and its peak memory: the best of 5 processes, with the worst in parentheses.

| | Time (ms) | Peak memory (MiB) |
| --- | --- | --- |
| C: read the rows, and keep nothing | 43 (46) | 18 (19) |
| zigo: `Step`, and keep nothing | 55 (55) | 33 (35) |
| C: copy the strings, and keep the rows | 61 (63) | 507 (507) |
| zigo: `Step`, and `append` to a `[]User` | 149 (169) | 1726 (2030) |
| zigo: `Collect` into a `[]User` | 100 (118) | 1459 (1745) |
| zigo: `Table`, then read every row | 61 (62) | 276 (277) |
