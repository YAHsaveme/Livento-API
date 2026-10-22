# Disposable API load harness

Reviewed code imported from chore/load-test-harness658fc46. The measured2026-10-21 report is023-prep/LOAD_TEST_2026-10-21.md outside this repository. It proves API/DB behavior onS4 only; not production media capacity or a live SLA.

Prepare bin/{stream-service,ai-host-service,usage-service} as Linux amd64 static binaries from the reviewed candidate; copy migrations/*.up.sql from that same candidate here. Run only on an isolated, otherwise idle Linux test host: `LT_LEVELS="1 5 10 25 50" LT_DUR=40s bash run.sh all`. `run.sh` rejects running containers/Runner.Worker/load/RAM/disk pressure, builds only a private fake stack and always tears down its own stack. No S1/S2/S3 URL, real credential or provider is used. Docker is required; never run it alongside CI or production.

Synthetic JWTs carry email_verified=true/legal_version2026-10-21 to model verified, consenting test owners under the new merchant gate. This does not bypass verification for real accounts.

Remaining load evidence: Runtime/provider doubles, Kafka/Redis, comment bursts/duplicates/moderation/tenant isolation under load, separate load generator and3–5 paid real lives when authorized. Do not infer concurrent live capacity from these API numbers. LiveKit now uses a new project with ample quota; selfhosting deferred. GPU/LemonSlice off until owner enables.
