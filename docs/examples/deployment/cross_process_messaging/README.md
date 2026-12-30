# Coordinate Code workloads through the broker

Two Code workloads split a repository review and exchange findings through a
containerized Code broker. Agentgateway forwards inference separately. The
[cross-process deployment guide](../../../public/code/04-guides/03-message-broker/03-cross-process-messaging-demo.md)
covers the image builds, synthetic and live runs, and the resulting evidence.

From the repository root, run the offline runner tests:

```sh
python3 -m unittest -v docs.examples.deployment.cross_process_messaging.test_broker_demo
```

The [team workload](team/README.md) is the Go program run in each workload
container.
