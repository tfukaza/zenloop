# Subagents

This package owns child-capacity reservations and the model-facing spawn and
fork tools. [Child creation in the SDK](../../subagents.go) owns the live tree
and publishes children after initialization and checkpointing. [Subagent scenarios](../integration/subagents/)
cover host preparation, fork recovery, and parent-child concurrency.
