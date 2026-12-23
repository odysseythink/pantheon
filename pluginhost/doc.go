// Package pluginhost 承载插件宿主机制（自 odyBox backend/internal/odygame
// 下沉，Mentorion 设计 §2）：
//
//   - manifest.go：plugin.json 清单解析（`.ohmygame-plugin/plugin.json`，
//     对齐 Node shared/plugin-manifest.ts 的纯函数半边）；
//   - host.go：extension-host 进程的 NDJSON v4 协议（与 Node daemon fork 的
//     IPC 同 wire 形状，shared/extension-host-protocol.ts；限额、超时、崩溃
//     隔离常量逐字保留）；
//   - agenttools.go：`publisher__name__tool` 工具注入到 harness
//     tool.InvokableTool（执行走宿主 invoke kind "tool"）；
//   - grants.go / approvals.go：插件许可库（grants.json，schema 3）与工具
//     审批存（plugin-tool-approvals.json）；
//   - quickjs/：QuickJS WASM 沙箱（wazero）；
//   - surfaces.go：UI surface 扩展点（清单 `surfaces` 声明 + 受控桥接协议，
//     方法白名单 + 1MB payload 上限 + 插件身份由 Serve 参数绑定）。
//
// wire 协议与磁盘格式在本包逐字保持；odygame 改为引用本包是独立后续任务
// （spec 非目标：本期不让 odygame 完成插件机制切换）。宿主进程拉起按纯
// Node 语义（Electron 运行时须 ELECTRON_RUN_AS_NODE=1，StartHost 已设置）。
// Windows 下宿主子进程挂进本进程 Job Object（KILL_ON_JOB_CLOSE）防孤儿。
package pluginhost
