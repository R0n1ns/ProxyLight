# Load experiment results

Completed cases: 136. Suite full finished: True. Cleanup verified: True.

| Protocol | Result | Mean p99 overhead | 95% interval |
|---|---|---:|---:|
| h1 | inconclusive | — | — |
| h2 | pass | 1.442% | [0.228, 2.656]% |

h1: invalid generator/raw data or incomplete accounting.

Results apply only to the recorded local Docker profile. These are client HTTP transfer durations; DNS, connection waiting and TLS setup are retained separately in raw k6 metrics. Warmup used a separate generator invocation, preserving proxy/backend runtime and pools. Profiling runs are excluded from acceptance.

Mean paired relative p99 differences; percentile bootstrap over independent run pairs (10000 resamples, seed 42). Request samples are not treated as independent repeats.

See cases.csv, analysis.json and charts/*.png/*.svg. Invalid scenarios cannot prove a performance target.

## Artifact bundle

Raw request samples remain in the local bench/results directory. This bundle contains summaries, profiles, charts, and source.zip. Go application sources are unchanged from measurement; the analyzer and documentation were updated afterward.

### acceptance-pairs

![acceptance-pairs](charts/acceptance-pairs.png)

### fault

![fault](charts/fault.png)

Load/observer quality invalid; resource observations only. See analysis.json for exclusions.

### latency-rps

![latency-rps](charts/latency-rps.png)

### overhead-ratio

![overhead-ratio](charts/overhead-ratio.png)

### reload-client-latency-errors

![reload-client-latency-errors](charts/reload-client-latency-errors.png)

### reload

![reload](charts/reload.png)

### resources-rps

![resources-rps](charts/resources-rps.png)

### router-microbenchmarks

![router-microbenchmarks](charts/router-microbenchmarks.png)

### soak

![soak](charts/soak.png)

Load/observer quality invalid; resource observations only. See analysis.json for exclusions.
