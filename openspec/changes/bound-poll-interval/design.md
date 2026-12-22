## Decisions

Check whole seconds against the maximum signed 64-bit nanosecond count divided by the number of nanoseconds per second. Checking the sign after multiplication would miss overflows that wrap to a positive duration.

Keep the check with the conversion in `internal/config` so startup and resume use the same duration. Apply configuration defaults first. Setup checks explicit input directly so it still rejects zero and negative entries before saving.
