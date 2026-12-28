# MCP Gate Benchmark Baseline

- **Go**: `go1.27.5` (`linux/amd64`)
- **Iterations per scenario**: `5`

## Scenario Results

| Scenario | Calls | Logical Ops | Calls / 10 Ops | Req Bytes | Resp Bytes | Trunc Rate | Err Rate | P50 (µs) | P95 (µs) |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `S1_explore_naive` | 9 | 9 | 10.00 | 252 | 15708 | 0.0% | 0.0% | 95 | 5419 |
| `S1_explore_batched` | 3 | 9 | 3.33 | 393 | 10690 | 0.0% | 0.0% | 544 | 6132 |
| `S1_explore_symbol` | 2 | 9 | 2.22 | 218 | 2755 | 0.0% | 0.0% | 392 | 901 |
| `S2_refactor_naive` | 6 | 6 | 10.00 | 560 | 112 | 0.0% | 0.0% | 73 | 517 |
| `S2_refactor_batched` | 1 | 6 | 1.67 | 566 | 1748 | 0.0% | 0.0% | 240 | 319 |
| `S2_edit_mismatch` | 2 | 1 | 20.00 | 178 | 19 | 0.0% | 50.0% | 51 | 78 |
| `S3_large_payload` | 3 | 3 | 10.00 | 142 | 21858 | 66.7% | 0.0% | 579 | 7130 |
| `S4_checks_compact` | 1 | 2 | 5.00 | 134 | 43 | 0.0% | 0.0% | 206282 | 210948 |
| `S4_checks_full` | 1 | 2 | 5.00 | 131 | 157 | 0.0% | 0.0% | 177200 | 195286 |

## S5 Protocol & Schema Overhead

- **Tools exposed in `tools/list`**: `31`
- **Total `tools/list` wire bytes**: `19371 B` (`18.92 KB`)
- **Sample `tools/call` framing**: `710 B` wire vs `591 B` raw body (`+119 B` envelope)

### Top 10 Largest Tool Schemas

| Tool | Schema Bytes |
| :--- | ---: |
| `git_commit` | 1937 |
| `git_split_commit` | 1584 |
| `batch_search` | 1103 |
| `apply_edits` | 1089 |
| `git_commit_context` | 959 |
| `read_slices` | 883 |
| `run_checks` | 776 |
| `read_skill` | 632 |
| `list_skills` | 583 |
| `quick_outline` | 579 |
