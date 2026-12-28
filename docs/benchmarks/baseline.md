# MCP Gate Benchmark Baseline

- **Go**: `go1.27.5` (`linux/amd64`)
- **Iterations per scenario**: `5`

## Scenario Results

| Scenario | Calls | Logical Ops | Calls / 10 Ops | Req Bytes | Resp Bytes | Trunc Rate | Err Rate | P50 (µs) | P95 (µs) |
| :--- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `S1_explore_naive` | 9 | 9 | 10.00 | 372 | 15819 | 0.0% | 0.0% | 65 | 5642 |
| `S1_explore_batched` | 3 | 9 | 3.33 | 393 | 10690 | 0.0% | 0.0% | 278 | 11740 |
| `S1_explore_symbol` | 2 | 9 | 2.22 | 218 | 2755 | 0.0% | 0.0% | 398 | 548 |
| `S2_refactor_naive` | 6 | 6 | 10.00 | 710 | 190 | 0.0% | 0.0% | 79 | 171 |
| `S2_refactor_batched` | 1 | 6 | 1.67 | 566 | 1748 | 0.0% | 0.0% | 253 | 399 |
| `S2_edit_mismatch` | 2 | 1 | 20.00 | 228 | 32 | 0.0% | 50.0% | 69 | 91 |
| `S3_large_payload` | 3 | 3 | 10.00 | 142 | 21858 | 66.7% | 0.0% | 414 | 4232 |
| `S4_checks_compact` | 1 | 2 | 5.00 | 134 | 43 | 0.0% | 0.0% | 190906 | 230154 |
| `S4_checks_full` | 1 | 2 | 5.00 | 131 | 157 | 0.0% | 0.0% | 169704 | 184362 |

## S5 Protocol & Schema Overhead

- **Tools exposed in `tools/list`**: `22`
- **Total `tools/list` wire bytes**: `11120 B` (`10.86 KB`)
- **Sample `tools/call` framing**: `710 B` wire vs `591 B` raw body (`+119 B` envelope)

### Top 10 Largest Tool Schemas

| Tool | Schema Bytes |
| :--- | ---: |
| `git_split_commit` | 1002 |
| `git_commit` | 972 |
| `batch_search` | 941 |
| `apply_edits` | 914 |
| `read_slices` | 748 |
| `run_checks` | 682 |
| `read_file` | 497 |
| `git_commit_context` | 472 |
| `quick_outline` | 471 |
| `manage_job` | 455 |
