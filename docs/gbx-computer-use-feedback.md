# gbx computer-use 浏览器自动化反馈

> 主题：窗口 / 标签定位与句柄稳定性的几个问题

| 项 | 内容 |
| --- | --- |
| 类型 | bug / 改进建议 |
| 领域 | gbx-computer-use（浏览器自动化） |
| 日期 | 2026-12-30 |
| 场景 | 在真实 Chrome 中对本地 Web 应用做布局走查：多窗口、Modal 弹窗、iframe、页面内 JS 执行 |

## 整体评价

工具链整体可用：`browser_read_page`（text）、`ui_list_windows`、`ui_inspect`（web_only / query）、`ui_act`（press）、`ui_screenshot`、`run_batch` 都能正常工作。下面是走查过程中遇到的几处影响自动化稳定性的问题，按影响从大到小排列。

---

## 1. AX window_id 与 Chrome AppleScript 窗口 id 不互通（影响最大）

**现象**

- `ui_list_windows` 返回的 `window_id`（如 `122408`）在 AppleScript 里用不了；Chrome 的 `id of window` 是另一套编号（如 `93001297`），两者无法直接对应。
- 新开一个窗口后，AppleScript 的 `window 1` / `tab 4 of window 1` 索引发生漂移，原来的引用报 `invalid index (-1719)`，只能靠枚举（标签数量 / 窗口边界）反查到底哪个窗口是哪个。

**复现**

`ui_list_windows` 拿到 `window_id` → 在 `osascript` 里用该 id 或 `window 1` 引用 → 报无效索引，或操作到了错误的窗口。

**建议**

让 `ui_act` / 浏览器内 JS 执行也能接受 AX `window_id` 作为稳定目标；或在工具文档里说明两套 id 的关系，以及按 id 定位窗口的方法。

---

## 2. 页面 JS 执行默认落在「活动标签页」，缺少防呆

**现象**

- `execute active tab javascript` 打到的是当前活动标签。当活动标签因为用户点击或新窗口而改变时，JS 会静默打到错误页面，且没有任何告警。
- 本次就因此把某个 GitLab 标签的 404 页误当成被测应用接口的 404，围绕它排查了好一会儿（后来靠响应头里的 `x-gitlab-custom-error` 才辨认出来）。

**建议**

浏览器内 JS 执行支持按 tab id / URL 精确指定目标标签；或在活动标签 URL 与预期目标不符时给出告警。

---

## 3. 过期无障碍句柄 press 时行为不明确（正确性隐患）

**现象**

- 无障碍句柄带 generation 前缀（`s1:e1`、`s2:e2`…），DOM 变化后旧句柄即失效。
- 走查时每次操作前都重新 `ui_inspect` 来规避，但没有验证「press 一个过期句柄」会发生什么——如果它会误点到复用同一位置的旧元素而不是报错，对自动化是正确性风险。

**建议**

`press` / `set_value` 命中过期或 generation 不匹配的句柄时明确报错，而不是静默操作。

---

## 4. `ui_inspect` 对 portal / 弹窗内容会截断（次要）

**现象**

- `max_nodes` 较小时，React portal 挂在 DOM 末尾的弹窗内容会被截掉（返回里有 `truncated: true`）。
- `query` 过滤对带文本的元素（按钮）有用，对 `textarea` 这类无文本节点无效，弹窗表单只能退回 AppleScript JS 操作。

**建议**

支持只 inspect 指定子树 / portal，或对 `web_only` 模式提高默认节点数。

---

## 补充：设计取舍，非 bug

`ui_screenshot` 截的是整个窗口（含标签栏、地址栏、书签栏），没有「仅网页内容区」的选项。做布局核对时需要心里扣除浏览器外壳。属设计取舍，提一下供参考。

---

## 附：本次走查中工具表现良好的部分

- `browser_read_page`（text 格式）提取页面内容干净、可用 `tab_index` / `window_index` 精确定位。
- `ui_inspect`（web_only + query）能拿到按钮等可交互元素的句柄。
- `ui_act`（press）后台点击正常，不抢焦点。
- `run_batch` 组合「点击 + 截图」顺畅。
- `ui_screenshot` 按 `window_id` 落盘稳定。