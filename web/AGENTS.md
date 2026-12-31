# web/AGENTS.md — 管理台前端开发规范

动前端代码前先读根目录 [AGENTS.md](../AGENTS.md)。

## 1. 技术栈与目录

- Vue 3（`<script setup lang="ts">`）+ TypeScript + Vite + Vue Router + Pinia + Naive UI。
- 目录约定：
  - `web/src/api.ts`：统一 HTTP 请求封装（`apiFetch`、`ApiError`、401 处理）；组件内禁止裸用 `fetch`。
  - `web/src/types.ts`：与后端 DTO 一一对应的类型定义；改后端接口时同步更新。
  - `web/src/utils/config.ts`：`isLockedBy`、`sameValue`、`sourceLabel`、`errorText` 等配置工具。
  - `web/src/components/`：跨页复用组件（`ShellLayout`、`SettingField`、`ListInput`）。
  - `web/src/views/`：各管理页面视图。
- Naive UI 组件按需显式 `import`，模板用到的每个 `N*` 组件都必须出现在 import 中。

## 2. 配置与锁定字段纪律

- 所有支持动态修改的配置项必须展示来源（`db` / `file` / `env` / `default`），并对 `isLockedBy(locked[key])` 为真的字段禁用输入。
- **编辑提交只发变更且未锁定的字段**：参考 `ProvidersView.vue` 的 `form.initial` 与 `locked` 过滤逻辑，严禁把被 `file`/`env` 锁定的只读字段原样带入 `PATCH` 请求体（否则后端会拒绝整个请求）。
- **多字段保存按钮的禁用条件**：仅当「没有任何未锁定字段发生变更」时禁用，不得用 `locked(a) || locked(b)` 把未锁定的另一字段一并锁死。
- 密钥字段编辑时留空表示保持不变；不把脱敏掩码 `****` 当作新值校验或提交。

## 3. 交互与验证

- 破坏性操作（删除会话、删除提供方、删除世界书/经验、解绑通道等）必须二次确认，并说明后果。
- 错误提示优先展示 `errorText(e)` 返回的后端中文信息；401 由全局登录流程接管，页面不重复弹出无关报错。
- 改动 `web/` 后必须执行 `cd web && npm run build`（含 `vue-tsc --noEmit`），确保零类型错误且构建通过；如需打包进后端二进制，再重新执行 `go build`。
