## cardinalityd diff

- **Base:** `scrape stdin`, generated `2026-11-14T12:00:00Z`: 380 series, 380 analysed
- **Head:** `scrape stdin`, generated `2026-11-14T12:00:00Z`: 670 series, 670 analysed
- **Change:** +290 series, +290 analysed, +$0.20/month estimated
- **Metrics:** 2 changed, 1 added, 1 removed, 1 unchanged
- **Labels:** 2 added, 1 removed on the metrics both reports have
- **Findings:** 1 added, 1 resolved

### Metrics

| Metric / label | Status | Base | Head | Delta |
|:---|:---|---:|---:|---:|
| `grown` | `changed` | 200 | 500 | +300 |
| ↳ `id` | `changed` | ~200 | ~500 | +300 |
| ↳ `user` | `added` | - | 50 | +50 |
| `gone` | `removed` | 50 | - | -50 |
| ↳ `x` | `removed` | 5 | - | -5 |
| `fresh` | `added` | - | 40* | +40 |
| ↳ `y` | `added` | - | 40 | +40 |
| `relabelled` | `changed` | 30 | 30 | 0 |
| ↳ `new` | `added` | - | 3 | +3 |
| ↳ `old` | `removed` | 3 | - | -3 |

The numbers are series for a metric and distinct values for a label; ~ marks an estimate.
Numbers marked * are of a metric incomplete in base or head: they compare partial data.

### Findings added

| Metric | Label | Finding | Confidence | Distinct values |
|:---|:---|:---|---:|---:|
| `fresh` | `y` | `numeric-id` | 70% | 40 |

### Findings resolved

| Metric | Label | Finding | Confidence | Distinct values |
|:---|:---|:---|---:|---:|
| `gone` | `x` | `hex-id` | 60% | 5 |

### Warnings

- `head has 1 incomplete metric, whose numbers describe only part of the series`
