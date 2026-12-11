# Architecture

Detailed architecture documentation will be completed as components are implemented.

## Components

- `turnstile`: Reverse proxy combining the per-request adaptive gate and per-user virtual waiting room.
- `gradebook`: Fragile results portal backend used to demonstrate and measure overload collapse.
- `crowd`: Open-arrival load generator with coordinated-omission checks.
- `bench`: Experiment orchestrator for reproducible multi-container runs.
- `report`: Benchmark analysis, chart generation, and Markdown reporting.
