# Agent resource mounting

Build and refresh the agent's skills and docs namespaces. The caller supplies
the assigned sources and chooses which namespaces to rebuild.
[Agent resource setup](../../agent_resources.go) publishes the catalog and
selects its workspace view. [Resource](../../resource/) owns the filesystem.
