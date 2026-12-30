# Tool discovery during compaction

Compaction replaces older conversation history with a text summary in a checkpoint user message. The schemas travel separately as structured tool definitions. With `load_tools`, ZenLoop keeps the agent's loaded names and rebuilds the new request's initial declarations, including tools that previously arrived through inline updates. Appending an inline declaration can preserve an earlier cached prefix. Compaction rebuilds that prefix.

With Gemini retrieval, compaction can retain relevant schemas from earlier search results and send them directly in the rebuilt request's `tools` field. The model can search again for a schema that compaction drops. If a protected part of the conversation needs signed Gemini history that cannot be safely reset, ZenLoop defers compaction. After compaction on hosted OpenAI or Anthropic, tools remain in the deferred catalog and may need another search.
