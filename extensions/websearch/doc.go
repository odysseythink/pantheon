// Package websearch provides web-search backends in two families behind one
// import: a REST provider registry (tavily/brave/google/kimi/searchfree with
// credential-led selection) and an MCP-over-HTTP client (remote Model Context
// Protocol search endpoints such as Exa and Parallel, plus schema-driven
// custom endpoints). Shared by odyBox (chat web_search tool + dashboard probe)
// and odyGame (agent web_search tool).
package websearch
