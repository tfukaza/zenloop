# Remote tool execution

A tool worker lets the application run selected tools in a separate process. The agent runtime still owns the conversation, model requests, and decisions about which tools are available. It registers a proxy for each remote tool alongside any locally executed tools.

The worker owns its tool implementations and execution resources. It authenticates the client, checks the tool contract, and validates the call before execution. The application validates the returned result. Model clients, credentials, and conversation state stay with the application unless the operator separately provisions a worker dependency.

The ADK provides the protocol. The host decides where to deploy the worker and what filesystem, network, and credentials it receives. A worker process, a container, and a separate machine give operators different placement options. The isolation boundary depends on that deployment.

- [Deploy an ADK tool worker](../tool-worker-deployment.md)
- [Tool call workers reference](../tool-workers.md)
- [Code tool containers](../../code/architecture/containers.md)
