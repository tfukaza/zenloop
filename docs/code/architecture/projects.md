# Project configuration

Code builds an agent's configuration from session settings, shared defaults, and settings for the selected agent. Session settings establish resources and connections. Defaults provide a common starting point. Agent settings select the values and capabilities for a particular definition.

Settings have different owners. The host supplies provider clients and other resources that may be reused. The project describes the desired agents, tools, and skills. At session startup Code resolves these inputs into the ADK definition.

An agent can request a refresh of its configuration or resource catalogs when the host enables that capability. Code applies a successful reload at a safe turn boundary. Other running agents keep their resolved configuration, and a failed reload leaves the previous version in effect.

- [Code project configuration reference](../configuration.md)
- [Configuration reloads reference](../../sdk/catalog-refresh.md)
