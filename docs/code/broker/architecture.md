# Code Broker architecture

Code sessions in one backend can use its in-process broker. Separate Code backends can join an optional broker service to exchange direct messages or publish to shared channels. Each session still owns its conversation.

The service owns the messaging namespace, storage, and service policy. Clients connect to that namespace from their own processes. Receiving a message gives the client work to handle locally, such as delivering the message to a session or saving the result of consumption.

- [Broker delivery](delivery.md)
- [Run the message broker](../broker.md)
- [Code Broker reference](api.md)
