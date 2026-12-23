# Local SQLite ownership

Use `OpenManaged` on macOS or Linux for a database shared by local processes. Every process registers the same handlers and compatibility version. One process initializes the database and runs mutations through the serialized SQLite writer. Other processes open query-only pools and forward calls over a private Unix socket. An existing reader can acquire ownership on its next call after the previous writer exits.

| ManagedOptions field | Contract |
|---|---|
| Path | A local database file. The adjacent lock governs ownership. All writers must use this API. |
| Version | Include the schema and handler protocol versions. Peers must agree before submitting a mutation. |
| Init | Optional initialization and migration function, called under the ownership lock on every promotion. |
| Handlers | Named operations. Validate payloads and commit the idempotency key and result with the mutation in one transaction. |
| MaxBytes | Admission budget for aggregate request payloads, default 256 MiB. Remote calls receive a busy error before submitting their payload if the budget is occupied. Successful results have no separate size limit. |
| RuntimeDir | Private, user-owned directory for Unix sockets, default `/tmp/commons-db-<uid>`. Use the same short absolute path across peers. |
| SpoolDir | Optional absolute Linux tmpfs mount directory shared by the processes. Omit to transfer data directly over the socket. |
| SpoolThreshold | Remote payload size at which to use a configured spool, default 4 MiB. |

Restrict database directories to the intended user and keep the adjacent ownership lock file in place while any process uses the database. The transport checks peer UID. It does not authenticate different applications running as that user.

Call `Reader()` for local queries. Use `Call(ctx, operation, payload)` to submit a mutation. A transport failure after submission leaves its outcome unknown. Check the persisted result by request key before retrying. The spool is volatile and may be lost on restart. Close the managed handle after all local callers finish.

Run the subprocess ownership example and the Linux tmpfs integration case from the module root with `gavel test ./sqlite`. The subprocess fixture in `managed_test.go` shows initialization, registration, remote append and promotion.
