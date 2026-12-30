# Local Code with keychain credentials

The runner copies the [Stock fixture](../repository/README.md), uses a local Code
CLI with an Anthropic key stored in the OS keychain, and writes a report and
transcript to an output directory. The
[local keychain guide](../../../public/code/04-guides/04-deployment/01-local-keychain-demo.md)
walks through executable signing, credential setup, and the opt-in live run.

From the repository root, run the offline validation and runner tests:

```sh
python3 -m unittest -v docs.examples.deployment.local_keychain.test_repository_demo
```
