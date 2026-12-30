---
slug: sdk/architecture/teams
---

# Agent teams

It is rare for modern agents to operate on its own. More likely, you would want to orchestrate a __team__ of agents or define specific __workflows__.

## Hierarchy

In ZenLoop, every agentic task begins with a singe __root session__, which contains a single __root agent__. Similar to tools, agents can have other agents assigned to it as __subagents__ which it can call to offload tasks. When a subagent is spawned, a new __child session__ for it as well.

```mermaid
flowchart TD
accDescr: The root session contains the lead agent. Two child sessions branch from the root. One contains the test reviewer and the other contains the schema reviewer.
    subgraph Root["Root session"]
        Lead["Lead agent"]
    end
    subgraph Tests["Child session"]
        TestReviewer["Test reviewer"]
    end
    subgraph Schema["Child session"]
        SchemaReviewer["Schema reviewer"]
    end
    Root --> Tests
    Root --> Schema
```

## Shared Context

Every agent has access to a context that is specific to that agent session, mainly used for passing states between callbacks within the agent. It also can access the root session's context, useful for passing states between agents in the same root session. These are intended for managing internal states of the agents, i.e. states that are not visible to the LLM.

To pass data between agents in a way that makes it visible to the agents themselves, you should have them write messages to the filesystem, write tools for that purpose, or use ZenLoop's __agent messaging__ feature.

## Agent messaging

An agent worker is a process that hosts agents and their sessions. Workers connected to the same broker can exchange messages. A direct message uses the recipient's agent ID and goes to that agent's inbox. A broadcast uses a channel ID and queues a copy for each eligible subscriber.

ZenLoop Code keeps each worker's agent roster local so it stays useful as more workers join. A worker can use a named channel as its public point of contact on the shared broker. Broker policy determines which agents can discover and use the channel.

A team can use direct messages alone. For shared channels, subscribing joins an existing channel, so a misspelled name cannot create a new one. Hosts can give selected agents a tool to create and join channels.

Urgent messages can steer a busy agent between turns. Normal messages wait until the agent is about to finish its task. Either kind can wake an idle agent when wakeups are enabled.

[Agent teams example](../../03-reference/04-agent-teams.md)
