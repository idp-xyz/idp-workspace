# ADR-0001：IDP Workspace 的设计

状态：已接受（2026-11-04）
范围：idp-workspace（企业工作入口：工作空间、应用注册与安装、工作收件箱、工作上下文、动作契约、应用桥）
依据：IDP TELOS 系统架构 v1.0（五大独立子系统）、仓库工程架构 v1.0（idp-workspace = UI / Experience，所有任务状态只经 HOST / EER API 访问）、idp-host ADR-0001、idp-eer 运行时 API（`contracts/openapi/runtime-v1.yaml`）、idp-cmi ADR-0001

## 1. 背景

架构基线把 Workspace 定为企业的工作入口："独立企业应用平台，不是简单 AI 聊天 UI"，组成为 App Shell、App Registry、H5 App Runtime、App Bridge SDK、Work Context、Work Inbox、Action Contract、审批与人机协作。它权威持有的是工作空间、应用安装与配置、界面与协作状态、工作 Inbox；它**不得**持有业务领域事务、Agent Harness 状态、EER Checkpoint，也不得把界面缓存当作审批记录。允许的调用：Workspace → HOST（Agent API / AG-UI），Workspace → EER（Task / Approval 公共 API）。

开工前核对了两个下游的公开接口（2026-11-04）：

- **idp-host**：`POST /v1/agents/{ref}/runs` 以 AG-UI `RunAgentInput` 建运行（`Idempotency-Key`），`GET /v1/runs/{id}` 读状态，`GET /v1/runs/{id}/events` 以 SSE 流式给出事件；JWT 的 `tenant_id` 与 `roles`（`host-user`）声明决定身份。没有租户级事件流，也没有跨线程的待确认列表。
- **idp-eer**：`POST /v1/executions/{id}/approval` 以 `{tenant_id, decision: approved|rejected, actor_id}` 对 T2 审批作决定（202；409 不在等待审批；403 actor 与令牌不符）；租户与 actor 由运行时配置按 (`iss`, `sub`) 映射。**没有**列出待审批或执行的接口，也没有对外的事件订阅或 webhook。

因此 Workspace 不能"拉"出全企业的待办；收件箱必须由拥有事项的系统**推入**。

## 2. 决策

| # | 决策 | 理由 |
|---|---|---|
| D1 | **单一 Go 服务 + 前端包**：`idp-workspace` 是一个 Go 二进制（API，PostgreSQL），前端以 TypeScript 包交付（M1：`packages/bridge` 应用桥 SDK；M2：`apps/web` 壳）。工作空间是租户内的命名空间，成员带工作空间内角色（小写名），租户管理员可管理全部工作空间 | 与 HOST / CMI 同一套运维形态（单二进制、RLS、静态镜像）；前端与后端独立发布 |
| D2 | **应用注册与安装**：应用以清单 `idp.workspace.app/v1` 发布（名称、语义版本、标题、发布者、可选 H5 入口 URL、申请的桥能力、动作契约、可选配置 JSON Schema）。发布不可变：同名同版本再发布只在摘要（规范化 JSON 的 sha256）相同时幂等成功，否则 409；发布可被撤销（撤销后已安装的仍在但不可用）。安装把某版本装进工作空间并带配置（按清单的配置 Schema 校验，带 `revision` 与 If-Match）；每个工作空间每个应用一份安装，升级即改版本 | 应用是第三方代码，需可追溯、可撤销；配置错误应在安装时而非运行时发现 |
| D3 | **工作收件箱是视图，不是决定**：生产者（角色 `ws-producer` 的服务：EER 侧适配器、HOST 侧适配器、应用后端）按 `(producer, externalRef)` 幂等地放入事项：种类 approval / task / run / notification，标题、摘要、权威对象引用 `ref {system, kind, id, url?}`、指派（主体与 / 或工作空间角色，均空 = 全体成员）、优先级、到期、可执行的动作（应用 + 动作 + 预置输入）、实体引用。只有生产者能把事项置为 resolved / withdrawn 并写结果；成员只能标记已读 / 归档（自己的视图）。成员从事项发起动作时，Workspace 把动作转给拥有者，**不**改事项状态——由拥有者确认后回写 | 架构基线："不可将 UI 缓存当作审批记录"；EER 无列表与事件接口，推入是唯一不伪造权威的方式 |
| D4 | **动作契约**：清单中的动作声明输入 JSON Schema、目标与可调用的工作空间角色。调用 `POST /v1/workspaces/{ws}/actions/invoke`：校验成员资格、安装存在且发布未撤销、角色、输入 Schema（与事项预置输入合并，成员字段优先），再转发：`host.run` → HOST `POST /v1/agents/{agent}/runs`（AG-UI 输入：动作输入作为 user 消息，工作上下文的实体作为 context）；`eer.decision` → EER `POST /v1/executions/{id}/approval`（执行 id 取自事项 `ref`（system eer、kind execution）或输入的 `executionId`，actor 为调用者主体）；`webhook` → 应用后端 URL（HMAC-SHA256 签名 `Idp-Signature: t=…,v1=…`）。每次调用记录为 Invocation（输入摘要、目标、结果引用或错误），按 `Idempotency-Key` 幂等。下游凭据按目标配置：`forward`（转发调用者令牌，需身份提供方签发含下游 audience 的令牌）或 `static`（服务令牌文件）；令牌交换（RFC 8693）留到 M2 | 动作必须由拥有决定的系统执行；Workspace 只负责"谁、在哪、以什么输入、被谁接收" |
| D5 | **工作上下文与应用桥**：每个成员在每个工作空间有一份工作上下文（实体引用、当前应用、线程、当前事项，带 `version`）。H5 应用在沙箱 iframe 中运行（`sandbox="allow-scripts allow-forms allow-same-origin"`：应用保留自己的源，桥才能核对来源，应用也能用自己的存储；不给顶层导航、弹窗与下载；应用入口与壳同源时壳拒绝装入，因为那时 same-origin 会让应用进入壳），与壳之间只走 `postMessage` 协议 `idp.bridge/v1`：请求 / 响应 / 事件三种消息；方法 `bridge.hello`、`context.get`、`context.set`、`actions.invoke`、`inbox.list`、`ui.notify`，事件 `context.changed`。壳只接受来自安装入口源（origin）的消息，只执行清单申请过的能力，绝不把用户令牌交给应用 | 第三方页面不可信；能力由清单声明并在安装时可见，桥是唯一通道 |
| D6 | **身份与角色**：JWT（生产 JWKS，开发 HS256），声明 `tenant_id`、`roles`；角色 `ws-admin`（工作空间、应用、成员、安装）、`ws-member`（在所属工作空间里工作）、`ws-producer`（放入与结束事项）。成员资格由 Workspace 自己的成员表决定 | 与 HOST / CMI 相同的身份约定 |
| D7 | **存储**：PostgreSQL，所有租户表 FORCE RLS，服务角色不得是超级用户或 BYPASSRLS；管理动作写审计 | 与 HOST / CMI 一致 |
| D8 | **契约** `idp.telos.workspace` 1.0.0：AppManifest（含 ActionContract、Target）、AppRelease、Installation、InboxItem、WorkContext、Invocation、BridgeMessage、Envelope（错误）。生产者副本在 `api/contracts/`，实现侧一致性测试钉住，登记到 idp-contracts | 应用开发者、生产者与壳都依赖这些形状 |

## 3. 里程碑

- **M1**（本 ADR）：服务（工作空间与成员、应用注册与安装、收件箱、工作上下文、动作调用与三种目标）、契约 1.0.0、`packages/bridge`（壳端与应用端，零依赖 TypeScript，Node 内置测试）、单元 / 契约 / 集成测试（假 HOST、假 EER、假 webhook）、镜像构建、CI。
- **M2**：`apps/web` 壳（React：收件箱、应用启动器、应用框架与桥）、应用令牌（Workspace 签发的短期、受众为应用后端的令牌）、收件箱实时推送（SSE）、HOST 运行结果自动入箱、下游令牌交换、与真实 idp-host 的 compose 联调。
- **之后**：EER 侧生产者适配器（属 idp-eer：T2 审批进入 Waiting 时推入 Workspace），需 EER 自己的 ADR。

## 4. 不做

- 不持有审批、运行、任务的状态（D3）；不缓存下游对象当作事实。
- 不做通用 API 网关：动作目标只有三种，且都按清单声明。
- 不在 Workspace 内做 Agent 推理或上下文检索：那是 HOST 与 CMI。

## 5. M1 实施结果（2026-11-04，WSL 实测）

- D1、D6、D7：单一 Go 服务（`cmd/idp-workspace`：serve / migrate / ensure-login / seed-tenant / dev-token），PostgreSQL 九张租户表全部 FORCE RLS，服务角色为超级用户或 BYPASSRLS 时拒绝启动；工作空间创建者成为 owner 成员；非成员访问工作空间一律 404。
- D2：发布按规范化清单的 sha256 判定幂等（键序与空白不同的同一清单得到同一摘要），同版本异内容 409；清单、动作输入与配置 Schema 在发布时编译（只允许对象 Schema，拒绝外部 `$ref`），入口与 webhook 必须 https（回环地址除外）；撤销后安装保留但不出现在成员的应用列表、不可调用、不可再安装。
- D3：事项按 `(producer, externalRef)` upsert（开放时 version + 1，已结束 409）；可见性 = 指派主体、指派角色与成员的工作空间角色相交，或无指派；结束只限生产者；成员标记只影响自己。
- D4：调用顺序为成员资格 → 安装与发布状态 → 动作 → 契约角色（管理员不豁免）→ 事项（开放、提供该动作、预置输入合并）→ 输入 Schema → 转发；失败以 `{error, invocation}` 应答并记录；`Idempotency-Key` 按请求哈希重放或 409。`host.run` 以调用者令牌（forward）建运行、run id 即幂等键、工作上下文的实体与线程进入 AG-UI 输入；`eer.decision` 以 `{tenant_id, decision, actor_id = 调用者}` 调用 EER，执行 id 取自事项引用或输入（两者不一致时 422）；`webhook` 以 `Idp-Signature` 签名、从不携带用户令牌、不跟随重定向。
- D5：`packages/bridge`：协议解析与契约逐项一致（测试读取 `schema.json` 的方法与事件枚举）；壳端忽略其他源与其他 frame 的消息、未申请能力的请求以 `CAPABILITY_DENIED` 拒绝、处理器内部错误不外泄；应用端只认壳的源、请求超时与关闭时拒绝；webhook 签名在 Go 与 TypeScript 两端用同一向量钉住。
- D8：契约 `idp.telos.workspace` 1.0.0（19 个定义），示例由 Go 值生成，闭合性与 Go 结构逐字段一致，拒绝用例覆盖清单、事项、桥消息与调用记录。

**验证**：单元（schema、dispatch、config、契约）、集成（workspaces-and-members、app-registry、installations、inbox-is-a-view、work-context、actions-go-to-the-owner、revoked-and-uninstalled、audit）、应用桥 11 项（Node 24、`tsc --strict`）、镜像构建与 compose 端到端全部通过。

**局限（不标 PASS）**
- 与真实 idp-host、idp-eer 的联调未做：EER 侧要由 T2 审批推入事项，需要 idp-eer 的生产者适配器；转发令牌模式要求身份提供方签发含下游 audience 的令牌（令牌交换留到 M2）。
- 没有前端壳（M2 的 `apps/web`）；应用桥只以内存通道测试，未在浏览器 iframe 中实测。
- EER 的 actor 取调用者主体；若 EER 的 (iss, sub) 映射给出不同的 actor id，决定会被 EER 以 403 拒绝（记录为失败调用）。

## 6. M2 决策（2026-11-04）

| # | 决策 | 理由 |
|---|---|---|
| D9 | **Web 壳**：`apps/web`（React 19 + Vite + TypeScript），与 `packages/bridge` 同属仓库根的 npm workspaces。构建产物由 Go 服务从 `IDP_WORKSPACE_WEB_DIR` 提供（`/` 与 `/assets/*`；入口页带 CSP：`default-src 'self'`，`frame-src` 限 https 与回环地址，`connect-src 'self'`），镜像内置该目录。壳的功能：工作空间切换、收件箱（含事项动作与确认）、应用启动器、应用框架（沙箱 iframe + 桥壳端：上下文读写、动作调用、收件箱列表、通知）。M2 的登录是开发模式下粘贴令牌（存 sessionStorage）；OIDC 授权码 + PKCE 留到 M3 | 前端与服务同版本发布、同源，避免 CORS 与令牌跨源；登录与身份提供方对接是独立的一块 |
| D10 | **收件箱推送**：`GET /v1/workspaces/{ws}/inbox/stream` 以 SSE 推送调用者可见、在游标之后变化的事项（事件 `item`，id 为 `<微秒时间戳>:<itemId>`，支持 `Last-Event-ID` 续传），服务端每 2 秒查询一次、15 秒心跳。浏览器端用 fetch 读流（EventSource 不能带 Authorization 头） | 不引入消息中间件；每连接一条按索引的查询，成本可控 |
| D11 | **运行结果入箱**：`host.run` 成功后，Workspace 以同一凭据跟随 `GET /v1/runs/{id}/events`（SSE）直到 `RUN_FINISHED` / `RUN_ERROR` 或 10 分钟，放入一项 `run`（生产者 `idp-workspace`，`externalRef = run:<runId>`，引用 host / run / id，只指派给调用者）：调用时即放入"运行中"，结束时更新为最后一段助手文本或错误；事项保持 open 供成员阅读后归档（它是通知，不是待决定的事）。跟随在进程内；重启时未完成的跟随丢失（不伪造结果）；丢失的由 D71–D73 在成员下次在场时补上 | 成员发起的 Agent 运行有结果可看，而不必回到 HOST；Workspace 只转述，不保存运行状态 |
| D13 | **壳里的管理界面**：持 `ws-admin` 的成员在导航里看到"管理"，含三页：工作空间与成员（新建工作空间、加 / 改 / 移除成员及其工作空间角色）、应用（粘贴清单发布、撤销、按版本安装或升级并填配置、卸载）、审计。界面只调用 `/api/v1`，服务端仍逐个判定；`GET /v1/me` 只给导航用。新增管理员可见的 `GET /api/v1/workspaces/{ws}/installations`（含已撤销版本的安装，成员的应用列表看不到它们）。升级安装时带当前 revision 作为 If-Match | 没有这一页，建工作空间、发布与安装应用只能手写 API 调用，壳不能独立使用 |
| D12 | **与真实 idp-host 联调**：`deploy/e2e.sh` 的 `HOST=1` 起 idp-host 镜像（及其确定性模型替身），Workspace 以 static 凭据（HOST 的开发令牌）调用；测试发布带 `host.run` 动作的应用，调用后在收件箱等到运行结果 | 证明 D4 / D11 在真实进程之间成立 |

## 7. M2 实施结果（2026-11-04，WSL 实测）

- D9：`apps/web`（React 19、Vite 7、TypeScript 严格模式）与 `packages/bridge` 组成仓库根的 npm workspaces；`deploy/build.sh` 构建壳并把 `dist` 装入镜像（`IDP_WORKSPACE_WEB_DIR`）。服务对非 `/api/`、`/v1/` 的 GET 提供壳：入口页 `Cache-Control: no-cache`、CSP（`default-src 'self'`、`frame-src https:` 与回环、`frame-ancestors 'none'`）、`X-Frame-Options: DENY`；`/assets/*` 不可变缓存；路径穿越回落到入口页；`/shell-config.json` 告诉壳是否开发模式。API 仍全部要求令牌。壳：工作空间切换、收件箱（优先级、实体、来源、动作按钮与 confirm、已读 / 归档）、应用导航、沙箱应用框架与桥、通知。
- D5 修订：浏览器实测发现不带 `allow-same-origin` 的沙箱 frame 的源是不透明的 `"null"`，桥的来源核对会丢弃全部消息；改为 `allow-scripts allow-forms allow-same-origin`，并拒绝装入与壳同源的应用（那时 same-origin 才危险）。
- D10：`GET /v1/workspaces/{ws}/inbox/stream`：首轮推送游标之后（或 `replay=open` 时全部）可见事项，之后每 2 秒查询变化，按 (itemId, version) 去重并保留 5 秒重叠窗口以免漏掉晚提交的事务；清除服务器写超时以维持长连接；浏览器端以 fetch 读流并按最后的事件 id 续传。
- D11：`host.run` 成功后放入"运行中"事项并在后台跟随 HOST 的事件流；结束后同一事项（`run:<runId>`）更新为"finished / failed / result unavailable"与最后的助手文本或错误，只对调用者可见。
- D12：`HOST=1 bash deploy/e2e.sh`：真实的 idp-host 镜像、worker 与模型替身；Workspace 以 HOST 的开发令牌（static）调用；四眼批准的 agent，经 Workspace 动作发起的运行在 HOST 上 COMPLETED，结果"Echo: Why is order 1001 late?"回到成员收件箱。
- 浏览器冒烟（`BROWSER=1`，Playwright + Chromium，CI 中运行）：开发令牌登录、收件箱、经流实时到达的事项、第三方应用页（手写 `idp.bridge/v1`，不用 SDK）在 frame 中拿到工作空间与上下文、`inbox.list` 被 `CAPABILITY_DENIED`、动作失败码 `TARGET_UNAVAILABLE` 原样回到应用、通知出现在壳里、应用看到的任何应答都不含令牌。它还发现并修复了壳每次渲染新建 API 客户端导致的请求风暴（组件测试钉住）。

**验证**：Go 单元（新增 runs）、集成（新增 inbox-stream、web-shell 两个场景，actions-go-to-the-owner 增加运行结果入箱）、前端（bridge 11 项、web 8 项、两者 `tsc --strict`）、镜像 + compose 端到端、浏览器冒烟、与真实 idp-host 的联调全部通过；`npm audit` 0。

**局限（不标 PASS）**
- 登录只有开发令牌；OIDC 授权码 + PKCE、应用令牌（Workspace 签发、受众为应用后端）、下游令牌交换留到 M3。
- 运行跟随在进程内，重启时进行中的跟随丢失（事项停在"运行中"）；forward 模式下用户令牌在跟随期间过期也会如此。（第 14 批起成员在场时补上，见 D71–D73。）
- 收件箱流是每连接轮询；大量并发连接时需要改为 LISTEN/NOTIFY 或消息总线。
- 与 idp-eer 的联调仍待 EER 侧生产者适配器。

## 8. M2 补充：管理界面（2026-11-04）

- D13 已实现：`apps/web/src/Admin.tsx`。服务端拒绝的原因（如 `CONFLICT`、`INVALID_MANIFEST`）原样显示给管理员；非法 JSON 在发出请求前就被拒绝。
- 验证：组件测试 15 项（管理页：建空间、加成员、发布、安装、升级带 revision、服务端拒绝、审计；导航：只有管理员有"管理"）；集成测试覆盖 `/v1/me` 与已撤销版本仍可见于管理员列表；浏览器冒烟新增整条管理员流程——管理员只用界面建 `eu-ops`、把 bob 加为 approver、发布并安装 `eu-desk`、在审计里看到四类操作、提交非法清单被拒；随后 bob 登录，看到新工作空间和应用，且没有"管理"入口。
- 局限：不能在界面里编辑清单（发布后不可变，改了要发新版本）；撤销理由用浏览器的 prompt 输入；没有用户目录，成员只能按令牌里的 sub 手填。

## 9. M3 决策（2026-11-04）

| # | 决策 | 理由 |
|---|---|---|
| D14 | **OIDC 登录**：壳以授权码 + PKCE（S256）作为公开客户端登录（`IDP_WORKSPACE_OIDC_CLIENT_ID`，发行者即 `IDP_WORKSPACE_ISSUER`），回调路径 `/callback`，校验 state；访问令牌存 sessionStorage，到期前用 refresh token 续期，失败则回到登录。`/shell-config.json` 告诉壳发行者与客户端；入口页 CSP 的 `connect-src` 加上发行者的源（发现文档与令牌端点由浏览器直接访问）。服务端照旧以 JWKS 验证令牌（`tenant_id`、`roles` 声明，受众 `idp-workspace`）；开发令牌只在开发模式可用 | 生产中用户由企业身份提供方登录；Workspace 不保存密码，也不代理登录 |
| D15 | **应用令牌**：清单可申请新能力 `identity.token`；桥新增同名方法。壳调用 `POST /v1/workspaces/{ws}/apps/{app}/token`，Workspace 以自己的 ES256 密钥签发 5 分钟的令牌：`iss` = `IDP_WORKSPACE_PUBLIC_URL`，`aud` = `idp-workspace-app:<app>`，`sub`、`tenant_id`、`workspace`、`app`、`appVersion`、`roles`（工作空间角色）、`jti`。公钥在 `GET /.well-known/jwks.json`。密钥来自 `IDP_WORKSPACE_SIGNING_KEY_FILE`（PEM，P-256）；开发模式缺省时启动时生成。`packages/bridge` 提供后端校验函数。契约 `idp.telos.workspace` 1.1.0：能力与桥方法各加一个枚举值 | 应用后端需要知道"是哪位成员、在哪个工作空间"，又不能拿到用户令牌（D5）；受众按应用分开，一个应用的令牌不能用在另一个应用 |
| D16 | **下游令牌交换**：目标凭据新增 `auth: exchange`（`exchange: {tokenUrl, clientId, clientSecretFile, audience}`）：以 RFC 8693 把调用者令牌换成受众为下游的令牌（Workspace 为请求方客户端），按（令牌摘要、受众）缓存到过期前 30 秒；运行跟随（D11）也用它。交换被拒时调用记录为 `TARGET_UNAVAILABLE` 并带身份提供方的错误码 | forward 要求一个令牌同时对多个受众有效，交换让每个下游只收到发给自己的令牌，且由身份提供方决定是否允许 |
| D17 | **EER 推入收件箱**：在 idp-eer 中，执行进入 T2 审批等待时放入 approval 事项（`externalRef = <execution_id>/approval`，引用 eer / execution，动作为批准 / 拒绝），审批被决定或过期时以对应结果结束该事项；以 `ws-producer` 身份调用，失败不影响执行（只记录）。属 idp-eer 的变更，按其 ADR 流程 | EER 没有列表与事件接口（第 1 节），由拥有者推入是唯一不伪造权威的方式 |

**验证要求**：真实 Keycloak（`OIDC=1 bash deploy/e2e.sh`）——浏览器经 Keycloak 登录页登录壳；以交换得到的令牌调用真实 idp-host（HOST 以 JWKS 验证）；应用后端以 JWKS 校验应用令牌。

## 10. M3 实施结果（2026-11-04，WSL 实测）

- D14：`apps/web/src/oidc.ts`：发现文档、PKCE（S256，32 字节随机 verifier）、state 校验（一次性，伪造或重放都拒绝）、授权码换令牌、refresh 续期、带 `id_token_hint` 的退出。服务端：`/shell-config.json` 给出发行者与客户端；入口页 CSP 的 `connect-src` 加入发行者的源；只有使用开发验证器时壳才显示开发令牌表单。新增 `IDP_WORKSPACE_SUBJECT_CLAIM`：Keycloak 的 `sub` 是不透明 id，以 `preferred_username` 作成员名，管理员才能按用户名添加成员。
- D15：`internal/apptoken`（ES256，kid 为公钥摘要，5 分钟，受众 `idp-workspace-app:<app>`）；`POST /v1/workspaces/{ws}/apps/{app}/token` 只对成员、已安装且已发布、清单申请了 `identity.token` 的应用签发；`GET /.well-known/jwks.json`。`packages/bridge` 的 `verifyAppToken`（Web Crypto，校验算法、kid、签名、iss、aud、exp、iat）。契约 `idp.telos.workspace` 1.1.0。
- D16：`auth: exchange`：RFC 8693，按（令牌摘要、受众）缓存到过期前 30 秒并清理过期项；身份提供方的拒绝码（如 `invalid_token`）出现在失败的调用记录里，下游收不到任何请求。运行跟随用同一路径取令牌。
- 端到端（`OIDC=1 BROWSER=1 bash deploy/e2e.sh`，本机，真实 Keycloak 26.8.1 与 idp-host）：Chromium 在 Keycloak 登录页以 bob 登录（授权请求带 PKCE），壳不再出现开发令牌表单；bob 从收件箱事项发起运行——壳的令牌受众只有 idp-workspace，HOST（以 Keycloak 的 JWKS 验证）接受的是交换得到的令牌，运行完成、结果回到收件箱；应用 Desk 经桥拿到应用令牌，Node 中以 `verifyAppToken` 和 Workspace 的 JWKS 校验通过（Go 签、TypeScript 验），同一令牌对另一个应用被拒；退出后再次登录要求重新输入密码。
- 契约 1.1.0 已登记到 idp-contracts。

**验证**：Go 单元（apptoken、exchange）、集成（app-tokens 场景）、前端（bridge 13 项、web 17 项）、开发模式浏览器冒烟与 OIDC 端到端全部通过。

**局限（不标 PASS）**
- OIDC 端到端需要 idp-host 镜像，未进 CI（CI 跑开发模式的浏览器冒烟）。
- 刷新令牌只在页面打开时续期；离开页面超过刷新令牌寿命就要重新登录。
- 应用令牌签名密钥的轮换：JWKS 只发布当前一把钥匙，换钥匙会让未过期的旧令牌立即失效（最长 5 分钟）。
- D17（EER 推入收件箱）在 idp-eer 中实现，见其 ADR。

## 11. D17 实施结果（2026-11-04）

- idp-eer ADR-038（PR #23）：`eer-projector` 跟随 Event Fabric 的 `execution.transitioned`：进入 T2 审批等待时以 `ws-producer` 身份放入 approval 事项（`externalRef = <execution_id>/approval`，动作为应用 `eer-approvals` 的 `approval.approve` / `approval.reject`），离开等待时按触发器结束（approved / rejected / expired，其余 withdrawn）。不改 EER 的工作流，不加 EER 表；启动时从头重放，依靠本服务的幂等（已结束的事项 409、不存在的事项结束 404）保证结果不变。
- 本仓库提供配套清单 `deploy/apps/eer-approvals.json`（两个动作都限 `approver` 角色、需确认，目标 `eer.decision`）。
- 联机验证：EER 的 `TestLiveWorkspace` 对真实 Workspace 镜像推入两项、结束一项、再以新投影器从头重放，两项状态不变；Chromium 中 approver 成员看到 "Approval needed: execution:…" 与"Approve / Reject"按钮。
- 未验证：从壳里点"Approve"到真实 EER（Temporal 中的 T2 执行）完成一次决定——需要 EER 的 OIDC 发行者与 Workspace 用户的主体映射。
- 2026-11-04 补充：上面"未验证"的一条已由平台验收证明——idp-telos-go `deploy/compose/e2e.sh` 的 PATH B 中，bob 从收件箱批准一个真实的 T2 执行（Temporal 中的 idp-eer），Workspace 以令牌交换调用 EER，EER 记录 bob 的批准、完成执行并结束事项（idp-telos-go ADR-0001 §5）。

## 12. D18：运行等待确认时的入箱（2026-11-06）

| # | 决策 | 理由 |
|---|---|---|
| D18 | **等待确认不是结束（修订 D11）**：idp-host 遇到需要所有者确认的工具调用时，运行停在 `AWAITING_INPUT`，事件流以一条 `outcome.type` 为 `interrupt` 的 `RUN_FINISHED` 结束（`interrupts[]` 带 `type: confirmation`、工具名与 `expiresAt`）。运行跟随不再把它当作结束：同一事项（`run:<runId>`）更新为"<动作标题> — awaiting confirmation"，摘要写明要调用的工具、Workspace 里暂时不能确认、请求何时过期（过期按拒绝处理），`dueAt` 设为最早的过期时间；随后立即以最后的事件 id（`after`）重连事件流，跟到真正的 `RUN_FINISHED` 或 `RUN_ERROR`，再按真实结果更新事项（finished / failed，`dueAt` 清空）。D11 的 10 分钟上限只计运行在跑的时间：遇到确认请求，跟随期限延到 max(原期限, 最晚过期时间 + 10 分钟)。事件流不带 id、无法续读时，事项记为 result unavailable | 原来的跟随把等待确认当成运行结束：事项显示 finished，之后再不更新，HOST 上的运行却在确认或过期之后才真正结束（2026-11-06 本机复现）。HOST 默认的确认超时（900 秒）比 D11 的 10 分钟长；HOST 最迟在过期时让运行继续，之后运行仍有 10 分钟。重连在中断后立即发生，而 HOST 只在建流时校验凭据（流上每 15 秒一次心跳，服务端没有写超时），所以交换或转发得到的令牌在等待期间过期不影响已经建立的流。不改契约：事项结构、动作与 `dueAt` 字段都是已有的；在 Workspace 里确认要等契约与平台目录的变更 |

**实施结果（2026-11-06，WSL 实测）**

- `internal/runs`：`read` 记下 SSE 的 `id`，可从 `after` 续读，并解析 `RUN_FINISHED` 的 `outcome`（对象 `{"type":"interrupt","interrupts":[…]}`，也认裸字符串 `"interrupt"`）；`Follow` 改为循环：遇到中断就放"awaiting confirmation"事项并重连，直到运行真正结束；最后一段助手文本跨重连保留。`Follower.Store` 改为只含 `PutItem` 的接口，`*postgres.Store` 满足它，调用方不变。
- 本机复现环境（不在仓库内）：Workspace（static 凭据）、idp-host、idp-mcp 的注册服务与网关、测试替身上游，agent 对 `minimal__echo` 要求确认。修复前后对比：
  - 等到确认过期：修复前，暂停时事项就成了"finished｜The run finished without a text answer."，过期后不变；修复后，暂停时为"awaiting confirmation"（`dueAt` 为过期时间），过期后更新为"finished｜Result: error: the confirmation request expired"。
  - 过了运行期限再确认（发布件 `runTimeoutSeconds` 30、`confirmationTimeoutSeconds` 120，所有者在第 35 秒确认）：修复前事项始终是 finished；修复后暂停时为"awaiting confirmation"，确认后更新为"failed｜RUN_TIMEOUT the run exceeded its time limit"。

**验证**：Go 单元（runs 新增 5 项：中断解析；等待后正常结束；确认后以超时失败；到"过期时间 + 上限"而不是到上限才放弃；事件流没有 id 时不猜测）、集成（新增 run-awaiting-confirmation：真实 PostgreSQL，假 HOST 先给中断、再在续读的流上给结果，核对事项的标题、摘要、`dueAt`、续读的 `after` 与最终结果）、`make test`、`make test-integration`（PostgreSQL 17）全部通过；本机复现环境的两个场景如上。

**局限（不标 PASS）**
- 跟随仍在进程内：等待期间 Workspace 重启，事项会停在"awaiting confirmation"；等待中连接断开时不重连，直接记为 result unavailable（重连所需的令牌可能已经过期）。持久化跟随与令牌续期留待后续。（仍然没有持久化跟随；这些事项从第 14 批起在成员在场时补上，见 D71–D73。）
- Workspace 里还不能确认；static 凭据下运行的所有者是 Workspace 的服务身份，成员本人在 HOST 上也确认不了（403），只能等过期。
- 最终事项只反映运行的结局。idp-host 的期限问题——过了 `runTimeoutSeconds` 再确认，工具照常执行，运行随后以 `RUN_TIMEOUT` 失败——在事项上只显示为 failed，看不出工具已经执行。
- 每个等待中的运行占一个 goroutine 和一条到 HOST 的长连接，最长为确认超时加 10 分钟（HOST 允许确认超时到 86400 秒）。
- `outcome` 与 `interrupts` 的形状来自 idp-host 的实现与 AG-UI，不在 `idp.telos.host` 契约里，消费方契约测试钉不住；中断里的 `expiresAt` 精确到秒，`dueAt` 可能比 HOST 记录的过期时间早不到一秒。
- 没有跑 `make test-web` 与浏览器冒烟：这次没有改界面，复现环境用的是不带网页壳的镜像。

## 13. 从界面发起（2026-11-06）

| # | 决策 | 理由 |
|---|---|---|
| D19 | **壳里的发起入口**：导航里的"发起"列出已安装应用中不依附事项的动作——目标不是 `eer.decision`，契约未限定角色或与成员在本工作空间的角色相交——并按动作的输入 JSON Schema 生成表单（字符串、数字、整数、布尔、枚举各成控件，其余按 JSON 填写；必填与类型在提交前检查），以 `POST /v1/workspaces/{ws}/actions/invoke` 发起；`host.run` 的结果照 D11 回到收件箱 | 只声明动作、没有页面的应用此前只能经 API 发起；服务端照常按 D4 校验成员资格、角色与输入 Schema，壳只收集输入。`eer.decision` 决定的是一个打开的事项，留在事项上 |
| D20 | **应用读到自己发起的运行结果**：桥的 `inbox.list` 对每个事项仍只给标题、种类、优先级、状态与实体；对该应用为本成员经 `host.run` 发起的运行（以成员的调用记录为准）所对应的 run 事项，另给 `externalRef` 与 `summary`。契约的 `result` 不约束字段，不改契约版本 | 聊天式的应用页要显示 agent 的回答；放开所有事项的内容会让第三方页面读到别的系统的审批与结果，只放开它自己替成员请求的那一份 |

**验证要求**：前端单元（表单生成与输入转换、按角色与目标筛选、D20 只放开自己的运行）；开发模式浏览器冒烟里从"发起"提交一个动作并看到服务端的应答；平台 kind 部署中成员从"发起"与应用页各问一次 agent、在界面里看到回答（idp-telos-go `tests/kind/full.sh`）。

## 14. D19、D20 实施结果（2026-11-06，WSL 实测）

- D19：`apps/web/src/Launcher.tsx`（`launchable`、`fieldsOf`、`buildInput` 为纯函数）；导航在有可发起的动作时显示"发起"；成员的工作空间角色取自 `GET /v1/workspaces/{ws}`，取到之前不列任何动作。
- D20：`bridgeHandlers.ts` 的 `inbox.list` 并行读取收件箱与成员的调用记录（`GET /v1/workspaces/{ws}/invocations`），只给本应用以 `host.run` 发起的运行的 run 事项附上 `externalRef` 与 `summary`；读调用记录失败时按"没有自己的运行"处理。
- 前端单元：bridge 13 项、web 22 项（新增发起入口 4 项、D20 1 项）；`BROWSER=1 bash deploy/e2e.sh` 的冒烟从"发起"提交 Demo 的 Ping，壳显示服务端的 `TARGET_UNAVAILABLE`。
- 平台 kind（idp-telos-go `MODEL=live` 的 `tests/kind/full.sh` 与浏览器）：bob 从"发起"问订单助手，回答（本机模型、引用 CMI 中的规定）约 2 秒后进收件箱；在平台的"助手"应用页（`idp.bridge/v1` 手写客户端）中文提问得到引用规定的回答、让代码助手算 2 的 100 次方得到沙箱的输出——应用页只读到它自己发起的运行的内容。

## 15. 我的记忆（2026-11-06）

| # | 决策 | 理由 |
|---|---|---|
| D21 | **成员查看并删除助手记下的对话记忆**：配置新增可选的 `targets.cmi`（形状与校验同 `targets.host`：`endpoint`、`auth: forward\|static\|exchange`、`exchange{tokenUrl, clientId, clientSecretFile, audience}`）。`GET /v1/me/memory` 读 idp-cmi 的 `GET /v1/memory/records?limit=100`（默认范围即调用者本人），返回 `{memories:[{id, content, createdAt, validUntil, source, ref, tags}]}`，新的在前，内容原样；`DELETE /v1/me/memory/{id}` 调 `POST /v1/memory/revoke {recordId, reason}`，返回 `{revoked:1}`；`DELETE /v1/me/memory` 先列出（100 条）再逐条撤销，返回 `{revoked:N}`。记忆属于人而不是工作空间，所以路径不在 `/v1/workspaces/{ws}` 之下，要求 `ws-member`。始终用**成员本人的令牌**（`exchange` 时换成 CMI 受众的令牌）调用 CMI，绝不用服务凭据，所以"哪些是他的"完全由 CMI 判定：别人的 id 只会得到 CMI 的 404，Workspace 不重试、不泄露。`id` 必须是 UUID，否则 422。CMI 的 404、403 原样以 404 NOT_FOUND、403 FORBIDDEN 透传；其余 4xx 为 502 `TARGET_REJECTED`，5xx、超时、交换失败为 502 `TARGET_UNAVAILABLE`（与 D4 的分发一致）。每次删除写审计 `memory.delete`（资源为记忆 id，"全部"时为空；详情只有 `count`，从不含内容）。未配置 `targets.cmi` 时三个端点答 404 `NOT_CONFIGURED`，壳据此隐藏"记忆"页 | 助手（idp-host）会把对话记进 CMI；成员应当看得见、删得掉。由 CMI 判定归属，Workspace 就不会成为越权删除的入口；用成员自己的令牌，则删除在 CMI 的审计里也是成员本人所为 |

**界面**：导航里的"记忆"（仅当 `GET /v1/me/memory` 不是 404 NOT_CONFIGURED 时显示）列出记忆：内容超过 300 字符时截断并可"显示更多"，显示记录日期、到期日、来自哪次运行；每条有"删除"，另有"删除全部"（走壳已有的确认对话框）；没有记忆时显示"还没有记忆。和助手聊几句，它会记住。"；隐私说明不写死天数。

**依赖**：idp-cmi 允许 `cmi-reader` 撤销自己范围内的记录（idp-cmi 的变更，不在本仓库）；在那之前，删除会得到 CMI 的 403 并原样透传。

**验证**：Go 单元（配置校验：新增 `targets.cmi` 的 6 种非法与 3 种合法写法）；集成（真实 PostgreSQL，假 CMI 与假令牌端点：列出、删一条、删全部的路径、`Authorization` 为交换后的令牌而非成员自己的令牌、撤销请求体；别的成员猜 id 得 404 且只请求一次、对方记录不变、不写审计；CMI 不可达与交换被拒为 502；未配置为 404 NOT_CONFIGURED；审计不含内容）；前端单元（列出与截断、删一条后刷新、删全部先确认、空状态、失败提示、未配置时隐藏）。

**补充（联调发现）**：`DELETE /v1/me/memory/{id}` 先用成员自己的令牌列出"我的记忆"，id 不在其中就直接 404、不向 CMI 发撤销。原因：同时持有 CMI 管理员角色的人（联调里的 alice）经这个端点会撤销到别人的记录，因为 CMI 允许管理员撤销任何记录（CMI D26 只给读者放开自己作用域）。"我的记忆"以成员自己的列表为准。测试：`TestMyMemory/another-member-cannot-delete-by-guessing` 断言没有任何撤销调用；平台验收 PATH F 里 alice 删 bob 的 id 得 404。

## 16. 与 agent 对话（D22，2026-11-06）

起因：成员此前只能"发起一个动作，结果回到收件箱"，看不到 agent 怎么答、用了哪些工具、等了谁确认，也回不到上一次对话。idp-host 已经有线程、运行事件日志（AG-UI）、工具确认与取消，缺的是壳能经 Workspace 触达它们。

| # | 决策 | 理由 |
|---|---|---|
| D22 | **壳里的"对话"页，Workspace 做中继**：成员选一个已安装应用提供的 `host.run` 动作（输入是 `message`）所对应的 agent，发一条消息就是一次 `host.run` 调用（与 §13 同一条路径，带线程 id 时接着上一次对话）；页面实时显示这次运行（文字逐字流出、每个工具调用的参数与结果、用到的企业上下文），替成员处理等待确认的工具调用，可取消，可回到列表里的旧对话。后端新增只读与决定类中继端点：`GET /v1/workspaces/{ws}/conversations`、`.../runs/{run}`（含 `/events` 的 SSE 与 JSON、`/tool-calls`、`/tool-calls/{call}/decide`、`/cancel`）、`.../threads/{thread}/messages` 与 `/runs`。每次都用**成员自己**的令牌（换成 idp-host 的受众，D16），从不用 Workspace 自己的凭据；idp-host 仍是运行、消息、决定的所有者，Workspace 不存副本 | 对话是 idp-host 的事实，不该在 Workspace 再存一份；用成员的令牌，idp-host 的"只有运行的所有者能确认"（HOST D7）自然成立 |
| D22a | **只触达成员从这个工作空间发起的运行和线程**：`invocation` 记录里 `result.id`（运行）和 `result.threadId`（线程）是唯一的来源（迁移 `0002_conversations.sql` 加了这两个字段的索引）；路径里的 id 先按 `^[A-Za-z0-9_.:-]{1,128}$` 校验，再查成员自己的记录，不在其中一律 404（不泄露存在性），也不会为别人的 id 向 idp-host 发请求 | 中继不能变成"读任何运行"的后门；成员在别的工作空间或由别的途径发起的运行不是这个工作空间能展示的 |
| D22b | **事件流**：SSE 逐行转发并立即刷新，支持 `after` 与 `Last-Event-ID` 续传，客户端离开即取消上游请求；浏览器不接受事件流时返回 JSON。idp-host 返回的 401 说明的是 Workspace 的凭据被拒，不是成员的会话，不会让壳把成员登出；idp-host 的拒绝保留它的错误码与消息（描述运行），不暴露它的地址 | 流式体验与可恢复；错误归属清楚 |
| D22c | **渲染**：回答按受限的 Markdown 渲染（代码块、引用、列表、粗体、行内代码），全部从文本节点构造，不执行 HTML；壳增加浅色 / 深色（成员的选择，存在本浏览器，"跟随系统"为默认）；错误按码翻成人话（`errors.ts`） | 回答来自模型，不可信：不渲染 HTML；可用性 |

**与 §13、§15 的关系**：动作表单（§13）和应用桥（`actions.invoke` 的 `threadId`）仍是"发起一个动作"，对话页是为聊天做的界面；两者共用同一个 `host.run` 与线程。"我的记忆"（§15）读 idp-cmi，对话页读 idp-host，互不替代。

**验证**：Go 单元（`internal/api/runs_test.go`：中继 JSON 带上答案与成员的凭据、idp-host 的拒绝只带码与消息不带地址、没有凭据时的处理、事件流边到边转发、事件流的拒绝、id 的字符集校验）；集成（真实 PostgreSQL，假 idp-host，`conversations-relay`：跟随运行、决定工具调用、取消、读线程消息，对话列表只含成员自己的 `host.run` 调用、别的成员看到空列表）；web 单元（对话页、事件归并、Markdown、错误翻译）；真实 Chromium（`BROWSER=1 HOST=1 bash deploy/e2e.sh`）：登录后打开"对话"，发一条消息，看到回答流出、运行结束、对话出现在列表里。联调发现：壳此前用一次探测请求判断有没有"记忆"页，没配置时那次 404 被浏览器当成控制台错误，冒烟测试失败；改为 `/v1/me` 带 `memory` 标志，壳据此决定。

**限制**：对话页只列 `host.run` 且输入是单个 `message` 的动作；没有"重新生成"之外的编辑历史；列表只有这个工作空间里成员自己的对话。

**补充（2026-11-12，工具确认的端到端验证）**：此前"替成员处理等待确认"只有单元与集成（假 idp-host）两层证据。现已在真实平台上验证：注册一个 `careful-coder`（与沙箱助手同样的两个工具，但 `confirmation.tools` 把 `sandbox__sandbox_run` 设为 `confirm`），bob 在"对话"页让它跑代码——idp-host 停下运行，页面显示等待中的调用与它将要执行的参数（代码）、过期时间与倒计时，输入框在运行等待期间不可用；bob 点"允许"后决定经 Workspace 到达 idp-host，运行从中断处继续、工具卡片变为"完成"、回答里是沙箱的输出（`answer 42`，3 步 / 2 次工具调用）；同一对话里第二次提问点"拒绝"，该调用显示"已拒绝"且代码没有执行；刷新页面后历史从 idp-host 读回。平台验收固化为 `tests/kind/full.sh` 的 PATH I（同一条路径的 API 断言，外加：运行处于 `AWAITING_INPUT`、事件流里有 `idp.host/confirmation.required`、管理员 alice 对别人的运行与决定都得到 404、未知的 decision 得到 422）。

同时修掉一处隐患：浏览器冒烟里判断"运行已结束"用的是 `page.waitForFunction`，而壳的 CSP 是 `script-src 'self'`，Playwright 为这个谓词注入的求值会被拒绝（`unsafe-eval`）——只有在装了可对话的 agent 时才会走到那一行，所以此前没有暴露。改为等待终态选择器（`.turn.assistant.status-done|failed|canceled`）。

## 补充：导出我的记忆（2026-11-09）

`GET /v1/me/memory/export`（`ws-member`，要求 `targets.cmi`，否则 404 `NOT_CONFIGURED`）用成员本人的令牌调 idp-cmi 的 `GET /v1/memory/export`（CMI ADR D36），原样返回 `idp-cmi.memory-export.v1` 文档；审计 `memory.export`，详情只有 `count`。"记忆"页的"导出"按钮把它存成 `my-memory.json`。

## 17. D23：成员的文件（2026-11-13 决策与实施，平台 ADR-0002 阶段 1）

起因：office 档位（平台 ADR-0002 阶段 0）让智能体能在沙箱里做 Word / Excel / PowerPoint，但成员交不出自己的文件，也拿不到做好的文件。平台 ADR-0002 决定文件归 Workspace（F1），字节凭票据在沙箱与 Workspace 之间带外传递（F3、F4），交付物在对话页下载（F7）。

| # | 决策 | 理由 |
|---|---|---|
| D23 | **成员文件与运行的票据**。新表 `member_files`（迁移 0003，按租户强制 RLS）：所有者、所在工作空间、名称、媒体类型、大小、SHA-256、来源（`upload` 或 `run:<runId>`）、敏感级别（缺省 internal）、内容（PostgreSQL 的 bytea）、过期时间（缺省 30 天，每小时清除过期的）。接口只给所有者：`POST /v1/workspaces/{ws}/files?name=`（请求体就是文件）、`GET …/files`（`?source=`）、`GET …/files/{id}`、`GET …/files/{id}/content`（`Content-Disposition: attachment`、`nosniff`、CSP `sandbox`、`no-store`，壳里不渲染）、`DELETE …/files/{id}`；管理员也看不到别人的文件。收与交都检查文件：扩展名白名单（.docx .xlsx .pptx .pdf .png .jpg .jpeg .csv .txt .md），带宏的格式与包里的 `vbaProject.bin` 拒绝，内容须与扩展名相符，Office 包限部件数、解压后大小与压缩比；单个文件 25 MB，每个成员在租户内 200 MB / 500 个，名称只留一个路径元素。动作输入 Schema 用 `format: idp-file`（字符串或其数组，值为文件 id）声明收文件的字段；调用时这些 id 必须是调用者本人在这个工作空间的文件（否则 422），至多 10 个。`host.run` 的调用为这次运行（`ws_<invocation>`）签票据：每个附件一张读票据（租户、主体、文件、运行），再加一张写票据（租户、主体、运行、工作空间、至多 10 个文件、每个 25 MB），以 idp-host 契约 1.8.0 的 `idp.host/attachments` 与 `idp.host/delivery` 传过去。票据用应用令牌的 ES256 密钥签（D15），受众 `idp-workspace-files`，有效 60 分钟；`sub` 是成员令牌自己的 `sub`（网关转发给沙箱的调用者就是它，沙箱据此拒绝别人的票据），`owner` 是 Workspace 认的成员（`IDP_WORKSPACE_SUBJECT_CLAIM`，文件的所有者）——两者在 compose 里不同（`preferred_username` 与 Keycloak 的 UUID），实测前写成同一个会让每张票据在沙箱被拒。沙箱在**内部监听**（`IDP_WORKSPACE_INTERNAL_LISTEN`，只该让 idp-sandbox 到达）上凭票据取文件（`GET /internal/v1/files/content`）与交付（`POST /internal/v1/files`，名称在 `Content-Disposition`），交付的文件成为所有者的文件，来源 `run:<runId>`。对话页：动作收文件时输入框旁有附件按钮（上传后随问题发出），`idp.host/file.delivered` 事件与历史运行的交付物显示为可下载的文件；收件箱的运行事项列出交付的文件名 | 文件归成员：成员在壳里看、管、删；沙箱工作区是临时的，不适合当交付物的家。票据把权限缩到"这次运行、这个文件、这一小时"，沙箱不必拿未签名的转发身份（idp-mcp D43）向 Workspace 证明身份。内部接口分开监听，公开端口上没有凭票据就能取字节的入口。不渲染 Office 文件，壳就不解析不可信的文档 |

**配置**：`IDP_WORKSPACE_INTERNAL_LISTEN`（设了且有应用令牌密钥，`host.run` 才带票据；没有则附件被拒绝、运行不能交付，上传照常）、`IDP_WORKSPACE_FILE_MB`（25）、`IDP_WORKSPACE_FILE_QUOTA_MB`（200）、`IDP_WORKSPACE_FILE_QUOTA_FILES`（500）、`IDP_WORKSPACE_FILE_RETENTION_DAYS`（30）、`IDP_WORKSPACE_FILE_TICKET_MIN`（60）、`IDP_WORKSPACE_RUN_FILES`（10）。注意：开了票据，所有 `host.run` 都带交付许可，idp-host 因此需要 `IDP_HOST_CREDENTIAL_KEY`（否则 409）。

**验证**：单元（`internal/files`：票据往返，别的密钥、应用令牌、缺 run、篡改、过期都打不开；类型检查与名称；`internal/schema`：`idp-file` 格式与字段顺序；`internal/dispatch`：带文件的 `host.run` 送出的选项按钉住的 idp-host 1.8.0 RunOptions 校验通过，读写票据各自绑定成员、文件、运行与工作空间，没有签票据的配置时附件被拒；`internal/runs`：交付的文件名进入事项）；集成（`TestWorkspaceEndToEnd/member-files`，真实 PostgreSQL：上传与 7 种拒绝、非成员、只有所有者能列、读、下载，管理员与别的租户不行；carol 不能附 bob 的文件；运行拿到的读票据取回原字节，写票据、成员令牌、无票据都不行，公开端口上没有内部接口；凭写票据交付、宏与超大文件被拒、一次运行至多 2 个；bob 能下载交付物，carol 不能；过期票据失效；配额；删除后票据取不到）；壳（vitest：附件随问题发出、交付物可下载、历史运行的交付物归到对应的回合）。

**局限**：内容存在 PostgreSQL（单文件 25 MB 以内合适；更大或更多时换对象存储，接口不变）；敏感级别只有字段，外部模型的上限（平台 ADR-0002 F8）未实施；票据在有效期内可重复使用（没有一次性消费），由运行与文件范围、短有效期限制；历史对话里看不到当时附了哪些文件（运行的消息只有文字）。

## 18. D24：文件内容放进对象存储（2026-11-13 决策与实施）

起因：D23 把文件内容放在 PostgreSQL（单文件 25 MB 以内够用，RLS 与数据库备份直接覆盖）。平台已经在用 RustFS（kind 上的数据库备份目标），文件多了、大了，数据库就不该再背着它们：备份变大、表膨胀、连接被大对象占住。

| # | 决策 | 理由 |
|---|---|---|
| D24 | **文件内容可放在 S3 兼容的对象存储**（`IDP_WORKSPACE_FILE_STORE=s3`；缺省 `postgres` 不变）。数据库只留元数据，内容在 `files/<租户>/<文件 id>`（迁移 0004：`object_key`，`content` 可空，约束要求两者恰有其一且键名与行一致）。写：在持有所有者锁的事务里先传对象、再插行，事务失败就删掉对象，所以没有指向不存在对象的行。读：事务外取对象，**按数据库里的 SHA-256 与大小核对**，不符就拒绝（500，日志记下），对象存储里被改过的文件不会交给成员或沙箱。删与过期：先删行、再删对象。清扫：每小时随过期清理一起，列出每个租户前缀下超过 1 小时、没有行指向的对象并删除（上传进行中的对象有行之前不到 1 小时）。客户端是自己写的（路径风格请求、AWS Signature V4，约 300 行，以 AWS 文档的签名示例为单元测试），不引入 SDK。每个对象都要求服务端加密（SSE-S3，`IDP_WORKSPACE_S3_SSE`，缺省开）。密钥只从文件读（`_S3_ACCESS_KEY_FILE`、`_S3_SECRET_KEY_FILE`），启动时列一次桶，不通就拒绝启动。之前写在数据库里的文件照常可读，不迁移 | 对象存储没有行级安全，隔离靠"只有 Workspace 拿得到这组密钥"：所以**文件用自己的存储实例和桶，不与数据库备份共用**（共用 RustFS 的根密钥，Workspace 就能读写删除备份）。SHA-256 本来就在行里，核对它把对象存储从"可信"降为"只负责保管" |

**配置**：`IDP_WORKSPACE_FILE_STORE`（postgres | s3）、`IDP_WORKSPACE_S3_ENDPOINT`（http(s)://host:port）、`_S3_BUCKET`、`_S3_REGION`（us-east-1）、`_S3_ACCESS_KEY_FILE`、`_S3_SECRET_KEY_FILE`、`_S3_CA_FILE`（可选）、`_S3_SSE`（true）。桶由运维创建，Workspace 不建桶。

**验证**：单元（`adapters/blob`：AWS 文档的两个 SigV4 示例逐字节一致；对假服务的请求形状、路径编码、SSE 头、列表分页、404 / 超限 / 403 的处理且不把存储的错误详情外泄；配置拒绝）；集成（`make test-integration` 起一个按摘要固定的 RustFS 与 PostgreSQL；`TestFilesInTheObjectStore`：D23 的全部成员文件流程跑在对象存储上；行里没有内容、对象键与行一致；存储报告对象已加密；对象被改后下载得到 500 且不含改后的内容；删除与过期后对象消失；年轻的无主对象不清、过了时限的清掉、有行的不动）；平台 PATH J 走对象存储（compose 的 `files-s3`）。

**局限**：桶的备份与版本由运维负责（数据库备份不再包含这些文件）；对象存储只有一组密钥，没有按租户分开的凭据；kind 上的 Workspace 仍用 `postgres`（那里的 RustFS 是数据库备份目标，不共用；kind 上也没有文件进出沙箱）。

## 19. D25：交给 idp-host 的令牌绑定成员的会话（2026-11-13，配合 idp-host D38）

| # | 决策 | 理由 |
|---|---|---|
| D25 | `targets.*.exchange` 增加 `sessionBound`：交换时请求 `requested_token_type=refresh_token`，**只用返回的访问令牌，refresh token 丢弃**（不缓存、不转发、不记录）。平台的 compose 对 `targets.host` 打开它 | idp-host 要在运行中续期它的网关凭据（D38），而 Keycloak 只允许对"在用户会话里有客户端会话"的令牌再交换出 refresh token；Workspace 这一次请求就是为了留下这个客户端会话。Workspace 自己不需要续期，所以不保留 refresh token，少一个要保护的凭据 |

**验证**：`internal/dispatch` 的 `TestSessionBoundExchange`（请求的类型、下游只收到访问令牌、refresh token 不出现在任何请求里、关掉后恢复普通交换）；平台 PATH I、PATH K。

## 20. D26：跟随运行直到它自己的时限（2026-11-17）

起因：office-assistant 的运行时限是 30 分钟，跟随上限是固定的 10 分钟（D11）。2026-11-17 一次真实运行用了 12.5 分钟、以 `STEP_LIMIT` 结束，bob 的收件箱里却是"result unavailable … context deadline exceeded"：跟随者到 10 分钟主动断开，没有读到结局。

| # | 决策 | 理由 |
|---|---|---|
| D26 | 跟随者开始时读 `GET /v1/runs/{id}` 的 `deadlineAt`，跟到那个时刻再加 3 分钟；读不到（请求失败、没有这个字段）时仍用 `MaxWait`（默认 10 分钟）。确认等待的延长不变（D18：请求的过期时刻加 `MaxWait`）。3 分钟是给已经开始的那一步的：期限在模型调用或工具调用期间到点，运行要等这一步结束才失败，终态事件晚于 `deadlineAt` | 一次运行该被跟多久，由它自己的时限决定，而不是由一个对所有运行都一样的常数决定。断开后收件箱写的是跟随者自己的错误，用户看不到运行真正的结局 |

**验证**：`internal/runs` 的 `TestFollowLastsAsLongAsTheRun`（运行的期限晚于 `MaxWait`，跟随者在 `MaxWait` 之后仍在，结束后收件箱是 `STEP_LIMIT` 而不是 result unavailable；读不到期限的用例仍在 `MaxWait` 放弃）。2026-11-17 一次真实运行跟了 34 分钟，收件箱是"failed / STEP_LIMIT the run reached its limit of 120 steps"。

**局限**：令牌在打开事件流时校验一次，所以一次长运行靠这一条连接就够；流中断后重连（确认等待之后，D18）用的仍是开始时的令牌，而 D25 不保留 refresh token，令牌过期后的重连读不到后续事件，和以前一样。

## 21. D27：读票据只用一次，运行结束票据作废（2026-11-17，平台 ADR-0002 阶段 2 的一项）

D23 的票据在 60 分钟内可以反复出示：读票据每次都交出文件，写票据在运行的文件数上限内每次都收下一个文件。票据经过 idp-host 的数据库（加密）、网关与沙箱的内存和它们之间的连接；任何一处漏出去，拿到的人在这一小时里可以悄悄读那个文件，谁也不会发现。

| # | 决策 | 理由 |
|---|---|---|
| D27 | **读票据出示一次就用掉；一次运行结束，它的票据全部作废。** 迁移 0005 加两张按租户强制行级安全的表：`file_ticket_uses`（票据的 `jti`、运行、已用次数、票据自己的过期时刻）与 `file_runs_ended`（运行、何时结束）。内部文件端点在验过签名之后、交出或收下任何字节之前调用 `SpendTicket`：运行已结束则 401；读票据的使用次数先记账（`INSERT … ON CONFLICT … WHERE uses < 上限`，一条语句），超过上限则 409 `TICKET_SPENT`，消息写给 agent 看："这个附件已经拷进过工作区，一个请求里一个附件只能导入一次，接着用已经导入的那份"。上限是 `IDP_WORKSPACE_FILE_TICKET_READS`，默认 1。写票据不计次数：它的额度本来就是这次运行能交付的文件数（`IDP_WORKSPACE_RUN_FILES`，`PutFile` 在所有者锁下数）。运行跟随（D11、D26）看到运行真正结束（`RUN_FINISHED` 且不是等待确认，或 `RUN_ERROR`）时调用 `EndRun`；事件流跟丢了、放弃了则不调用，因为运行可能还在做事。两张表的行只留到票据本来也会过期的时刻，随每小时的过期清理删除。没有 `jti` 的票据不再能打开 | 用掉即作废，漏出去的读票据要么已经没用，要么被人抢先用了而让 agent 的导入失败，这个失败看得见（沙箱的工具结果、Workspace 的日志 `file ticket refused`）。先记账后交字节，两个同时到达的出示只有一个得到文件。写票据做不成"一次"：一次运行可以交付几个文件，兜底交付（idp-host D41）还会再用它；能做的是把它的寿命从一小时缩到运行本身那么长。运行结束由跟随者报告而不是由 idp-host 回调：跟随者本来就在读这条事件流，不需要新的接口和新的凭据 |

**代价与局限**：
- agent 把导入的原件改坏了，不能再导入一次。平台的 officecli skill 加了一句：附件只能导入一次，原件留着别动，在副本上改。沙箱在出示读票据之前先确认工作区是调用者的、路径合法（idp-sandbox `CanPut`），所以工作区 id 或路径写错不会白白用掉票据；但取回字节之后才出的错（文件检查不通过、写进工作区失败）仍然会。真遇到这种部署，把 `IDP_WORKSPACE_FILE_TICKET_READS` 调大。
- 跟随在进程内（D11）：Workspace 重启后未完成的跟随丢失，那些运行的票据就只按 60 分钟过期，和以前一样。（第 14 批起，补上事项的结局时一并作废，见 D73。）
- 运行在等待成员确认时没有结束，票据仍然有效，直到确认请求过期后运行真正结束。
- 幂等重放同一个 `host.run` 时 Workspace 会重新签一套票据（新的 `jti`），idp-host 用的是第一次存下的那套，新签的没人用。

**验证**：`internal/files` 的 `TestTicketsSayWhatTheyAllow`（票据有自己的 id 与过期时刻，两张票据 id 不同，没有 id 的打不开）；`internal/runs` 的 `TestFollowEndsTheRunsFileTicketsWhenTheRunEnds`（结束与失败都作废；跟丢了不作废；等待确认时不作废，确认后真正结束才作废）；集成测试（真实 PostgreSQL，`make test-integration`）的 member-files：读票据第二次出示得到 409 与那句话，8 个同时出示的只有 1 个得到文件，另一个租户的同名记录互不相干，假 HOST 的运行结束后未用过的读票据与写票据都是 401，别的运行的票据照常可用，过期的记录被清理。idp-sandbox 的 `TestAnImportSpendsTheTicketOnlyWhenTheFileCanLand`（三种落不了地的导入一次都没有出示票据；第二次导入把 Workspace 的话转给 agent）。平台 PATH J 没有重跑（那会重建正在运行的平台）。

## 22. D28：文件的敏感级别跟着文件走（2026-11-17，配合 idp-host D43）

`member_files.sensitivity` 从 D23 起就有，一直是缺省的 `internal`，没有地方能设，也没有人读。

| # | 决策 | 理由 |
|---|---|---|
| D28 | ① 上传接口收 `?sensitivity=`（`public`、`internal`、`confidential`、`restricted`，缺省 `internal`，别的值 422）。② `host.run` 的附件里带上级别，但只在它不是 `internal` 时带。③ 写票据带上这次运行所读文件里最高的级别（不低于 `internal`），运行交付的文件按这个级别入库 | idp-host 据此决定一个可能用外部模型的 agent 拿不拿得到这个文件（idp-host D43）。`internal` 不发送：它就是"没写"的含义，只认识契约 1.8.0 的 HOST 仍然收得下这样的文件；级别更高的文件遇到旧 HOST 是整个请求被拒绝（多余字段），而不是级别被悄悄忽略。交付物继承级别：否则读了机密文件写出来的摘要是 `internal`，下一次就能交给外部模型，上限等于没有 |

**没有做的**：壳里上传文件的界面没有定级的控件，已有文件不能改级别（要重新上传）；管理员不能按工作空间设缺省级别。钉住的 idp-host 契约副本换成 1.9.0（`tests/contracts/idp.telos.host/1.9.0/`）。

**验证**：`internal/files` 的 `TestTicketsSayWhatTheyAllow`（写票据的级别、未知级别签不出来、两个级别取高且不低于 internal）；`internal/dispatch` 的 `TestHostRunSaysHowTheFilesAreClassified`（internal 不发送，其余照发；写票据是最高的那个；发出去的选项满足钉住的 1.9.0 契约）；集成测试 member-files（带级别上传、未知级别 422、附件里的级别、读了 confidential 文件的运行交付的文件是 confidential）。

## 23. D29：运行结束的事项列出它用过的网页来源（2026-11-19，平台 ADR-0003 附录 D 任务 WS1，配合 idp-host D49）

起因：联网检索让 agent 的回答带 `[n]` 引用，成员却只能相信模型写的编号。idp-host 的 D49 在运行里记下工具真正返回过的来源，运行完成时把回答里的编号和来源对一遍，并在事件流的 `idp.host/run.sources` 里一次给出。Workspace 通过 D11 已有的"跟随运行"取得它，不另发请求，放进成员的收件箱事项，让成员能看到答案从哪里来、哪个编号没有对应的来源。

| # | 决策 | 理由 |
|---|---|---|
| D29-1 | **采集：跟随者读 `CUSTOM idp.host/run.sources`，不加请求。** 事件的值里只取 `sources` 与 `unverifiedCitations`（`droppedInvalid` 等计数不存）。跟随到 `RUN_FINISHED`（不是等待确认）且运行没有失败时，随最后一次 `PutItem` 写入事项；更早的"running"、"awaiting confirmation"事项不带来源。同一事件出现多次以最后一次为准；没有这个事件的运行没有来源 | 事件只在运行完成时发一次（idp-host D49-9），在最终事项上一并写入，事项只多一次更新，不多一次请求。D18 的重连不需要带着来源走：来源只在最后一段事件流里 |
| D29-2 | **Workspace 一侧把每个字段再校验一遍，不信任 HOST 的流。** `workspace.ParseRunSources`：①`n` 是 JSON 整数，1 到 1 000 000（`1.5`、`"3"`、`1e2`、前导零都不是）；②`url` 是字符串，不超过 2048 字节，**按解析后的结果**判断 scheme 为 http 或 https（不分大小写），有主机，没有用户信息，没有不透明部分，不含空白、控制字符、格式字符（含双向文字符）；③`title` 必须是字符串（可空）：无效 UTF-8 换成 U+FFFD，换行、制表符与各种空白折成一个空格，控制字符与格式字符（双向覆盖与隔离、零宽字符、字节序标记）去掉，空白折叠，超过 300 个字符截成 299 个加省略号；**标记不去掉**，`<script>` 以文字保存，在展示处转义；④`fetchedAt` 有则须是 RFC 3339，存为 UTC；⑤`sha256` 有则须是 64 位小写十六进制；`null` 与空串等于没有；⑥`cited` 缺省为假，不是布尔值则该条无效；⑦契约以外的字段（摘录）一律不存；⑧同一个 `n` 只留第一条，其余丢弃；按 `n` 升序，**至多 100 条**，多出的丢弃；一次事件最多读前 1000 条；⑨`unverifiedCitations` 只留 1 到 999 的整数，去重、升序、至多 100 个。**无效的条目整条丢弃，不修补**（标题的清理除外）。没有一条有效来源又没有无法核对的编号时，事项没有这两个字段 | 标题与地址来自网页，HOST 的清理是它自己的承诺，Workspace 要展示、要生成链接，所以自己再查一遍；把范围取成与 idp.telos.host 1.11.0 的 `RunSource` 一致（`TestWhatIdpHostsContractAllowsOfASourceTheFollowerKeeps` 逐项比对，并要求契约自己的示例原样通过），不比 HOST 更严也不更松，HOST 允许发布的来源不会被默默丢掉。scheme 看解析结果而不是文字前缀，`JaVaScRiPt:`、前导空白、`data:` 都因此挡住 |
| D29-3 | **事项上的形状：`InboxItem` 增可选的 `sources` 与 `unverifiedCitations`。** 存在 `inbox_items` 的两列（迁移 0006）：`sources jsonb`（数组，1 到 100 项）与 `unverified_citations integer[]`（1 到 100 个），都可为 NULL，没有来源的事项两列都是 NULL，接口里字段不出现（不是空列表）。表、行级安全与授权不变：能看到事项的人（被指派的成员、角色、或无人指派时的所有成员）看到来源，别人看不到；`GetItem`、`ListInbox`、`ChangedItems`、事项的 SSE 都经同一组列。**不进摘要文字**：摘要仍是模型的回答。只有 `run` 类事项能带来源 | 跟"已交付的文件"的先例不同：文件只是名字列在摘要前面（D23），来源要有结构（编号、标题、地址、时间、是否引用），摘要文字做不到安全地展示。结构化字段随事项走，权限就不用另外实现。字段只在 `ItemInput` 里以 `json:"-"` 出现：生产者接口（`POST /inbox/items`）收到 `sources` 是 400，来源只能由校验过 HOST 事件的跟随者写入；存储层 `PutItem` 再按 `ValidRunSources` 检查一遍（数量、编号唯一升序、scheme、标题已清理），是最后一道 |
| D29-4 | **契约 `idp.telos.workspace` 升到 1.3.0（只做新增）：** `InboxItem` 增可选的 `sources`（`RunSource` 数组，至多 100）与 `unverifiedCitations`（1 到 999 的整数，唯一，至多 100）；新定义 `RunSource`（`n`、`title`、`url`，可选 `fetchedAt`、`sha256`，`cited`；封闭）。示例增一个读过网页的运行事项。测试：`TestContractExamplesAreGeneratedAndValid`（示例由 Go 值生成）、`TestContractFieldsMatchGo`（`RunSource` 的字段与 Go 结构一致）、`TestContractAndGoAgreeOnWhatARunSourceIs`（schema 拒绝的、`ValidRunSources` 也拒绝，12 种） | 旧的消费者忽略新字段，旧的生产者不写它们 |
| D29-5 | **展示（内置页，`apps/web/src/Sources.tsx`）。** 运行事项在摘要下列出来源：编号 `[n]`、标题、**主机名**、"回答引用了它 / 回答没有引用"、"读取于 …"（没有 `fetchedAt` 写"只搜索到，没有读取"），下面一行是**完整地址**；引用过的来源排在前面，各组按编号。五个以内默认展开，更多时折叠，标题行写条数。**标题是文字节点**：React 把它当文字转义，不经 Markdown，不用 `dangerouslySetInnerHTML`；页面再清一遍控制字符与双向文字符。地址只有在**页面一侧也**通过检查时才是链接：文字必须以 `http(s)://` 加一个主机字符开头（浏览器的解析会把 `https:///x` 补成 `https://x/`，所以不能只信 `new URL`），解析后协议是 http 或 https，没有用户名密码，不含空白与格式字符；链接 `target="_blank" rel="noopener noreferrer"`，**链接文字就是完整地址**（浏览器将要打开的 `href`），并带 `title`。不是链接的地址只显示为文字。主机名取解析后的 `hostname`，国际化域名显示为 punycode，字形相近的域名就不会冒充别的站。有无法核对的编号时，来源列表上方一条 `role="note"` 的提示："回答引用了 [7]、[9]，它们不在这次运行的来源里：请先核对，再据此行事。"（单个编号用"它不在"）；没有无法核对的编号就没有这条提示。页面的 CSP 是 `script-src 'self'`、`style-src 'self' 'unsafe-inline'`，这次没有增加脚本，样式写进已有的样式表 | 地址与标题是网页的话，不是我们的话：标题可能含 HTML、Markdown 链接语法、双向覆盖（把 `invoice‮fdp.exe` 显示成别的扩展名）、`javascript:` 地址。完整地址放在文字里而不是只放在悬停提示里，是因为成员点之前需要看见它去哪里（触屏没有悬停） |
| D29-6 | **失败、取消、到时限、跟随丢失的运行不显示来源。** HOST 只为完成的运行发这个事件（idp-host D49-8），Workspace 不为此另发请求去读 `GET /v1/runs/{id}`。所以事项是 "failed"（`RUN_ERROR`，含 `CANCELED`、`RUN_TIMEOUT`）或 "result unavailable"（跟随到 D11 的上限、D26 的期限后断开，或流提前结束）时没有来源，即使运行读过网页。跟随断开时事件即使已经读到也不用：运行的结局不明，"回答引用了它"这类说法没有依据 | 失败的运行没有最终回答，"是否被引用"没有意义，列表里全是"没有引用"会误导；少一次请求、少一条要保护的路径（那次请求要用成员的令牌，而令牌在长运行里可能已过期，D20、D26）。代价写在"没有做的"。（第 14 批起，跟丢的运行补上结局时带来源，见 D73。） |

**升级顺序：先 HOST（idp-host D49，契约 1.11.0），后 Workspace。** 先升 Workspace 没有害处，但在 HOST 发这个事件之前它什么也不做；先升 HOST 时旧 Workspace 忽略不认识的自定义事件（`read` 对其他 CUSTOM 事件本来就不处理），事项没有来源。迁移 0006 只加两列，旧版本的服务照常读写。

**拿掉一个控制、看测试失败**（每一项在实现里拿掉一次，跑下列测试，失败后恢复）

| 控制 | 拿掉的东西 | 失败的测试 |
|---|---|---|
| Workspace 一侧的再校验（D29-2） | 跟随者不经 `ParseRunSources`，把事件的值直接解码进 `RunSource` | `TestTheFollowerReadsTheSourcesOfTheHostsEventAndWithoutOneThereAreNone`、`TestAHostileEventIsKeptCleanedOrNotAtAll`、`TestAnEventOfAHundredAndFiftySourcesKeepsAHundred` |
| scheme 检查（Go） | `ValidSourceURL` 不看 scheme | `TestEachKindOfInvalidSourceIsDroppedAndTheOthersStay`、`TestContractAndGoAgreeOnWhatARunSourceIs` |
| 用户信息（Go） | 不拒绝 `user:pw@` | `TestEachKindOfInvalidSourceIsDroppedAndTheOthersStay`、`TestAHostileEventIsKeptCleanedOrNotAtAll` |
| 标题清理（Go） | 标题原样保存 | `TestAHostileEventIsKeptCleanedOrNotAtAll`、`TestAValidSourceIsKeptAndTheListIsOrderedByNumber` |
| 100 条上限 | 不截断 | `TestNoMoreThanAHundredSourcesAreKeptWhateverTheHostSends`、`TestAnEventOfAHundredAndFiftySourcesKeepsAHundred` |
| 无法核对的编号的范围 | 去掉 999 的上限 | `TestUnverifiedNumbersAreIntegersFromOneToNineHundredNinetyNine` |
| 存储层的检查 | `PutItem` 不调 `ValidRunSources` | 集成 `run-sources`（直接写入 `javascript:` 来源被存下） |
| 只有 run 事项有来源 | 去掉 kind 判断 | 集成 `run-sources` |
| 生产者接口不收来源 | `ItemInput.Sources` 的 tag 去掉 `json:"-"` | 集成 `run-sources`（`POST /inbox/items` 带 `sources` 应为 400） |
| 失败的运行不带来源（D29-6） | 失败也写入 | `TestAFailedOrCutFollowShowsNoSources` |
| 来源按工作空间隔离 | `GetItem` 不按工作空间过滤 | 集成 `run-sources`（被指派的 bob 在 eu-ops 里按 id 取这个事项应为 404）；`inbox-is-a-view` 也失败 |
| 事项的可见规则 | 对 run 事项不套 `visibleItemSQL` | 集成 `run-sources`（同工作空间的 carol 按 id 取应为 404）；整体去掉时 `inbox-is-a-view` 先失败 |
| 转义（页面） | 标题改用 `dangerouslySetInnerHTML` | `Sources.test.tsx` 的 hostile title 用例（页面字节里出现 `<script`、`<img`） |
| scheme 检查（页面） | 去掉协议判断与"以 `http(s)://` 开头"两层 | `Sources.test.tsx` 的两个用例（有 `javascript:` 的链接）；只去掉其中一层时不失败：两层互为冗余，这是有意的 |
| 主机字符检查（页面） | 去掉 `EXPLICIT_HOST` | `Sources.test.tsx` 的地址用例（`https:///x`） |
| 用户信息（页面） | 不拒绝用户名密码 | `Sources.test.tsx` 两个用例 |
| 标题清理（页面） | 不去控制字符与双向字符 | `Sources.test.tsx` 两个用例 |
| `rel="noopener noreferrer"` | 去掉 | `Sources.test.tsx` 的列表用例 |
| 提示 | 永远不显示；永远显示 | `Sources.test.tsx` 的提示用例（两个方向） |

**验证**：`internal/workspace`（`TestAValidSourceIsKeptAndTheListIsOrderedByNumber`、`TestEachKindOfInvalidSourceIsDroppedAndTheOthersStay`：26 种无效条目、`TestNoMoreThanAHundredSourcesAreKeptWhateverTheHostSends`、`TestUnverifiedNumbersAreIntegersFromOneToNineHundredNinetyNine`、`TestATitleIsCleanedOfControlAndBidiCharactersAndCut`、`TestTheStoreCheckRefusesWhatTheFollowerWouldNotKeep` 与三个契约测试）；`internal/runs`（跟随者对 HOST 替身流的采集：有事件、没有事件、一条有效的都没有、含 `<script>`、`<img onerror>`、Markdown 链接、双向覆盖与 `javascript:` / `data:` / 用户信息地址的事件、150 条的事件、最终事项带来源且摘要不动、没有事件的运行没有来源、失败 / 取消 / 流提前结束没有来源，以及与 idp.telos.host 1.11.0 的消费方比对）；集成（`TestWorkspaceEndToEnd/run-sources`，真实 PostgreSQL：150 条含恶意标题的事件存成 100 条且已清理、`javascript:` 的那条不在；bob 看得到，同工作空间的 carol、另一个工作空间的成员 dan、被指派者在错的工作空间、另一个租户的 erin 都是 404；生产者接口带 `sources` 为 400；存储层拒绝 `javascript:` 来源与非 run 事项上的来源；没有事件的运行与失败的运行没有这两个字段）；壳（vitest `Sources.test.tsx`：列表各项、完整地址与 `rel`、两个方向的提示、没有来源时什么也不显示、恶意标题与地址的页面字节断言、`safeLink` 的 13 种地址）。契约测试钉住的 HOST 契约从 1.9.0 换成 1.11.0（`tests/contracts/idp.telos.host/1.11.0/`，与 idp-contracts 里的副本逐字节相同）。

**没有做的**：
- **失败的运行不显示它读过的来源。** 需要时是一次 `GET /v1/runs/{id}`（来源在运行的表示里，idp-host 对失败、取消的运行保留已收集的来源），代价见 D29-6。
- **事件之前没有增量**：运行进行中事项上看不到来源（idp-host D49-9 也没有增量事件）。
- **对话页（D22）不显示来源**：它按运行的事件流自己渲染；这次只做收件箱。
- **不检查地址是否可达，不取标题所指页面，不显示页面正文或摘录**（HOST 不存，这里也不收）。
- **`sha256` 不显示**：它只是第一段读到的正文的摘要（idp-host D49-4），展示出来会让人以为能校验整页。字段随事项返回，供以后的界面或审计用。
- **来源不进记忆、不进审计**；管理员也看不到别人的运行事项（可见规则没变）。
- **没有跑真实浏览器冒烟**（`tests/browser/shell.smoke.mjs`）：这次的检查在 jsdom 里做，页面字节是 React 的渲染结果。
- **idp-web 重定向造成的"冲突"计数、`cited` 的标记语法的盲区**是 HOST 的事（idp-host D49-5、D49-8），Workspace 只展示 HOST 给的 `cited`。

## 24. D30：已连接的服务（2026-11-22，外联桥计划 W1，配合 idp-mcp-bridge D16、D21 到 D32 与 idp-host D61）

起因：成员的智能体要用第三方 MCP 服务（GitHub、Notion 等），用的是成员自己在那里的账号。授权码流程与令牌由 idp-mcp-bridge 做和保管（计划 `docs/adr/idp-mcp-bridge-oauth-plan.md` 第 2 节）；成员在的地方是 Workspace，所以连接的页面、OAuth 的回调、客户端元数据文档的托管、对话里的"去授权"提示都在这里（计划选择点 1：回调落在 Workspace；选择点 3：不暂停也不恢复运行，成员授权后再问一次）。代码里这个功能叫 **connections**，不叫 bridge：`packages/bridge`（应用桥 idp.bridge/v1）已占了这个名字。

**对计划与桥的 API 的两处修正（实施中发现）**
- 计划与任务书说"在成员的**会话**里记下发起的授权""遵守 **CSRF** 规则"。Workspace 没有服务端会话，也没有 cookie：成员的会话就是壳存在 sessionStorage 里的 Bearer 令牌，所有改状态的请求都靠它认人，跨站请求带不上它，所以没有 CSRF 规则，也不需要。**第三方的重定向是一次普通的浏览器导航，没有 `Authorization` 头**，后端在这个 GET 里认不出是谁。所以"回调路由"是壳本身（后端的一个公开 GET 路由，`no-store`），壳取出重定向带来的参数，再用成员的令牌 `POST /v1/me/connections/callback`；"会话里的待完成连接"是一行存在 PostgreSQL 里、按（租户、主体）归属的记录。
- 桥的错误答案是 `{"error": "<码>", "reason": "<码>"}`（`error` 是字符串），Workspace 自己的下游客户端（`Downstream.Do`）读的是 `{"error":{"code"}}`，读不出码；所以这里自己写了一个小客户端，只认桥的固定码。

| # | 决策 | 理由 |
|---|---|---|
| D30-1 | **设置：`targets.connections`**（`IDP_WORKSPACE_CONFIG`）：`endpoint`（桥的内部 API，端口 8681）、`auth: exchange` 与 `exchange`（成员的令牌换成以桥为受众的令牌，`audience` 就是桥的 `IDP_BRIDGE_API_AUDIENCE`，`clientId` 是桥的 `IDP_BRIDGE_WORKSPACE_CLIENT`）、`publicUrl`（Workspace 的公网地址，只有协议与主机，https）、`testOrigins`（只给验收：可以是明文 http 的 `host:port`，对应桥的 `IDP_BRIDGE_TEST_ORIGINS`）。**没配置 = 功能关闭**：没有页面、没有路由（`/oauth/*` 回 404），`/v1/me` 的 `connections` 是 false，壳不显示入口。`auth` 只能是 `exchange`：桥只从换来的令牌取成员（桥 D16），转发成员自己的令牌或用服务凭据都会被它拒绝，服务凭据更不能指名一个成员。`publicUrl` 用 http 而不在 `testOrigins` 里，启动失败 | 与 `targets.cmi` 同一个形状；功能独立于应用令牌（不借 `IDP_WORKSPACE_PUBLIC_URL`，那个设置要求签名密钥）；错配在启动时说，不是在成员点按钮时 |
| D30-2 | **路由**（成员的，不在工作空间之下：一个人给自己连一次，所有工作空间通用）：`GET /v1/me/connections`；`POST /v1/me/connections/{id}/authorization`（正文 `{reviewer?, returnPath?}`，封闭）；`POST /v1/me/connections/callback`（正文 `{code, state, iss, error}`，封闭）；`DELETE /v1/me/connections/{id}/grant`；`DELETE /v1/me/connections/{id}/reviewer/grant`。公开的：`GET /oauth/callback`、`GET /oauth/client/{id}.json`。成员角色（`ws-member`，管理员通过）。连接 id 一律过 `^[A-Za-z0-9_-]{1,64}$`（桥的配置、HOST 的事件 D61-2 同一个模式），不符就是 404，不去问桥 | 路径里的 id 是进入桥的请求路径的，必须有界 |
| D30-3 | **开始连接**：成员点"连接"→ 后端用换来的令牌调桥的 `.../authorization` → 从返回的地址里取出 `state`，记下 **state 的 SHA-256**、连接 id、是否评审账号、返回路径、10 分钟的过期时间 → 然后才把地址交给壳，壳把浏览器送过去。**只跟随 https 地址**（http 只给 `testOrigins` 里的精确 `host:port`），要有主机、没有用户信息、没有片段、**恰好一个** `state`（16 到 512 字符），不符就是 502 `CONNECTIONS_UNAVAILABLE` 而且什么也没记；壳再检查一遍协议。地址带着 state，所以从不写日志 | 桥给的地址是浏览器要去的地方，不能是 `javascript:` 或带用户信息的地址；先记后放行，回调就一定找得到 |
| D30-4 | **待完成的连接在 PostgreSQL，不在内存**：表 `connection_pending`（迁移 0007，按租户的行级安全，服务角色只有 SELECT、INSERT、DELETE），主键（租户、主体、state 哈希）；库里只有哈希，没有 state、授权码或验证码。清单上有两个副本，内存里的记录在另一个副本上看不见；一个成员最多 20 条未完成的（旧的先走）；过期的在下一次开始时清掉；`return_path` 有 CHECK（相对路径：一个斜杠开头，第二个字符不是斜杠或反斜杠，没有反斜杠与控制字符）。"这个成员的会话"在这里的意思是（租户、主体），不是令牌：Keycloak 的会话标识（`sid`）不在 `Principal` 里 | 与桥的 `pending_states` 同一个办法；这是"授权的人就是发起的人"在 Workspace 一侧的一半（桥再核对一次，桥 D23） |
| D30-5 | **回调**：浏览器落在 `GET /oauth/callback`（壳，公开，`Cache-Control: no-store`，`Referrer-Policy: no-referrer`）。壳立刻把查询从地址栏与历史里去掉，**没登录就先登录、再回来一次**（重定向的参数存在 sessionStorage，10 分钟、用一次就删；OIDC 的登录会整页重定向，地址栏的参数会丢），登录后 `POST /v1/me/connections/callback`。后端：state 的哈希必须是**这个成员（同租户同主体）**的未用、未过期的待完成连接，先**消费**它（`DELETE … RETURNING`，两个并发的回调只有一个拿得到），不是就 400 `CONNECTION_STATE_INVALID`（不是你的、没有、用过了，不分哪种）或 `CONNECTION_STATE_EXPIRED`，**不调用桥**；是就用记录里的连接 id 调桥的 `…/callback`，`code`、`state`、`iss`、`error` 原样（正文里没有可以指名别的连接或地址的字段）。成功回 `{connection, status, returnPath, reviewer?}`，壳说"已连接：<名称>"，再回到记录的路径。桥拒绝了也算用掉。审计 `connection.connect` 记连接 id，没有 code 与 state。重定向里的 `error_description`、`error_uri` 不读也不传 | 回调是成员登录状态下才有意义的动作；"消费在先"让并发和重放都没有第二次 |
| D30-6 | **返回路径只能是 Workspace 自己的相对路径**（`ValidReturnPath`，Go 与壳各一份，契约的 schema 是第三份，三者由测试对齐）：长度 1 到 200，以一个 `/` 开头，第二个字符不是 `/` 或 `\`，只有可见 ASCII（其余百分号编码），解析后没有协议、主机、用户信息，**百分号解码后的路径**同样不以 `//` 开头、没有 `\`与控制字符，不是回调页自己（循环）。开始连接时检查，不符 422，什么也没调；回调的结果里壳再检查一遍，不符回 `/connections`；库里再有 CHECK。壳只回到成员自己的页面 `/connections/<id>`，所以没有开放重定向 | 记录的路径是下一次整页跳转的目标 |
| D30-7 | **成员读到的只来自固定的码**：桥的错误码与 `reason` 在各自的固定集合里才传（`authorization_failed` 的 `iss_mismatch` 等五个，`authorization_denied` 的 `access_denied` 等八个，`authorization_server_refused` 的九个）；集合外的 reason 换成一句固定的话，集合外的错误码是 502 `CONNECTIONS_UNAVAILABLE`。Workspace 的问题码 `CONNECTION_*` 的 `message` 要么是那个固定的 reason 码、要么是一句固定的英文；壳按码和 reason 选中文句子，**从不显示服务端的 message 原文**。桥的 401（Workspace 的凭据在桥那里不被接受）对成员是 502，不是 401，免得壳把成员登出。列表里每一项再校验：id 过模式（不符的不显示），`status` 与 `reason` 在固定集合里（`reason` 只在需要重新授权时），标题清成纯文字并截到 100 字，范围只留可见 ASCII | 第三方（或被攻破的桥）说的话不是给成员读的，也不是 HTML |
| D30-8 | **客户端元数据文档**：`GET /oauth/client/{id}.json`，不要登录（授权服务器来取）。取桥的 `GET /internal/v1/connections/{id}/client-metadata`（不带任何凭据，不换令牌），正文至多 64 KiB，必须是**一个** JSON 对象（后面没有东西），**`client_id` 必须逐字等于这个路由自己的完整公网地址** `publicUrl + /oauth/client/<id>.json`，才以 `application/json` 发出；否则 404（连接不存在、桥失败、文档超限、名字对不上都是同一个 404）。发出的是解析后重新编码的对象（键只有一个值：桥的字节里有重复键时，不同的解析器会取不同的值）。缓存 60 秒，失败缓存 15 秒，至多 256 项 | 文档不可能在不是它的 `client_id` 的地址上发出；这是 CIMD 的前提（授权服务器取到的文档必须声明自己的地址） |
| D30-9 | **对话里的提示**：运行事件 `idp.host/authorization.required {toolCallId, tool, connection}`（idp-host D61）：`connection` 必须是字符串且过 id 模式，`toolCallId` 非空字符串，否则不显示任何东西；事件里别的字段（`url` 等）不读、不存。通过的，在那次工具调用旁显示"需要先连接 <名称>"（名称取自成员自己的列表，没有就是 id，作文字），一个指向 **Workspace 自己的**页面 `/connections/<id>` 的按钮（`<a href>`，id 是检查过的；点击在壳里打开该连接）和"连接之后，再问一次"。**没有任何链接来自事件或工具的结果**；工具结果里写什么都不产生提示。没有"已连接的服务"页的工作空间（功能关闭）只显示那句话，不显示按钮。提示只在跟随运行的实时事件里出现：历史（线程的消息）里没有事件，重新打开旧对话不再显示 | HOST 的 D61-3：地址只能是 Workspace 自己生成的 |
| D30-10 | **页面**（`apps/web/src/Connections.tsx`）：每个连接的名称、状态（无需连接、未连接、已连接、需要重新授权）、原因的中文说明、已授予的范围；按状态给"连接""重新授权""断开"；**断开先确认**；有桥报告 `reviewer` 的运维另看到评审账号一栏：状态与"连接评审账号""断开评审账号"（断开的是评审账号的授权，不是成员自己的）；不显示 `reviewer` 的不显示这一栏。路径 `/connections` 与 `/connections/<id>` 打开这一页（后者把那个连接排第一并标出）。回调页的结果与失败用固定的话 | |
| D30-11 | **契约 `idp.telos.workspace` 升到 1.4.0（只做新增）**：新定义 `Connection`、`ConnectionAccount`、`ConnectionList`、`ConnectionAuthorization`、`ConnectionResult`（封闭；后三个是文档，进根的 `oneOf`），已有对象一个字都没变；示例由 Go 值生成。`api/openapi.yaml` 增上述路由。**`idp-contracts/idp.telos.workspace/1.4.0/` 与 `registry.json`、CHANGELOG 要平台一侧搬过去**（本任务不改平台仓库）；先搬契约再升 Workspace 没有顺序问题，它只加东西 | 版本规则：次版本只做向后兼容的新增 |
| D30-12 | **日志**：代码、state、验证码、令牌（成员的与换来的）、授权地址、state 的哈希都不进日志、指标、错误、审计；服务只记"桥没有应答"、"桥拒绝了（状态）"、"授权地址不可用（连接 id）"。GET `/oauth/callback?code=…&state=…` 的查询也不进日志：追踪的 span 名只含方法与路径 | 与桥 D31 同一条 |
| D30-13 | **杂项**：根目录的 `report-d822dfd2c3026eefa892b77fff3975fb.xlsx`（2026-11-06 的 e303ccd 误提交，测试数据）用 `git rm` 删掉，`.gitignore` 加 `/report-*.xlsx` | |

**运维要对应的配置**

| Workspace 一侧 | 桥一侧 |
|---|---|
| `targets.connections.publicUrl: https://workspace.example` | `IDP_BRIDGE_REDIRECT_URI` = `https://workspace.example/oauth/callback`（也是每个预注册客户端在第三方登记的重定向地址） |
| 同上 | 每条 `cimd` 连接的 `client.document` = `https://workspace.example/oauth/client/<连接 id>.json` |
| `exchange.audience` | `IDP_BRIDGE_API_AUDIENCE` |
| `exchange.clientId` | `IDP_BRIDGE_WORKSPACE_CLIENT`（桥只接受它作 `azp`） |
| `endpoint` 指向桥的 8681 端口；`networkpolicy.yaml` 要加这条出口 | 桥的网络策略只让 Workspace 到 8681 |

**升级顺序**：先桥（B2 以上），再 Workspace（迁移 0007，先跑迁移 Job）；Workspace 回滚时旧版本忽略那张表。

**拿掉一个控制、看测试失败**（每一项在实现里拿掉一次，跑 `go test ./internal/... `（连接、API、配置、契约）、`tests/integration -run ConnectedServices` 或 `apps/web` 的 vitest，失败后恢复；每次只拿掉一个，标注"一起"的是互为冗余的两层）

| 控制 | 拿掉的东西 | 失败的测试 |
|---|---|---|
| 功能关闭时没有路由 | 关闭时不再对 `/oauth/` 回 404；总是注册路由 | `TestConnectionsAreOffWhenNotConfigured` |
| `/v1/me` 如实说开关 | 永远是 true | 同上 |
| 开始时记下待完成连接（D30-3） | 不写 `PutPendingConnect` | `TestConnectRecordsThePendingConnect…`、`TestEveryCallToTheBridge…`、`TestAStateIsUsedOnce` 等 9 个 |
| 只跟随 https | 不看协议；对任何 http 开放 | `TestTheBrowserIsSentOnlyToAnHTTPSAddressTheBridgeGave`（`plain_http`、`javascript`、`scheme_relative`…） |
| 地址里没有用户信息 | 不拒绝 `user@` | 同上（`user_info`） |
| 地址里恰好一个 state | 不数 | 同上（`two_states`、`a_short_state`） |
| 绑定成员（主体） | 开始与回调都用固定的主体 | `TestACallbackWhoseStateThisMemberDidNotStartNeverReachesTheBridge`、`TestTheWholeConnectThroughTheHTTPSurface` 等 4 个 |
| 绑定租户 | 回调查找不带租户 | `TestACallbackWhoseStateThisMemberDidNotStartNeverReachesTheBridge`（同名的另一个租户的 bob） |
| 过期 | 不查过期 | `TestAnExpiredStateIsRefusedAndConsumed` |
| 找不到记录不调桥 | 找不到时仍用一个默认连接去调桥 | 4 个：`…NeverReachesTheBridge`、`TestAStateIsUsedOnce`、`TestAnExpiredState…`、`TestTheWholeConnectThroughTheHTTPSurface` |
| 一次用掉（库） | `TakePendingConnect` 只 SELECT | 集成 `TestConnectedServicesOnPostgres`（"taken twice"） |
| 按主体取（库） | 不按主体过滤 | 同上（另一个主体取到了） |
| 原样传递 | 丢掉 `iss`；去掉 `code` 的空白 | `TestTheCallbackPassesCodeStateIssAndErrorExactly…` |
| 开始时检查返回路径 | 不检查 | `TestOpenRedirectAttempts…`、`TestTheWholeConnectThroughTheHTTPSurface` |
| 返回路径：第二个斜杠、解析与主机（一起） | 同时拿掉第二字符检查与解析检查 | `TestOpenRedirectAttempts…`、`TestTheWholeConnectThroughTheHTTPSurface`、契约测试 |
| 返回路径：反斜杠（两处一起） | 字符循环与解码后的检查都不拒绝 `\` | `TestOpenRedirectAttempts…`、`TestContractRejectsWhatTheConnectionsCheckRefuses` |
| 返回路径：百分号解码后的路径 | 不检查解码后的路径 | 同上 |
| 返回路径：不是回调页 | 允许 | `TestOpenRedirectAttempts…`（`/oauth/callback`） |
| 库的 CHECK | 去掉 `return_path` 的 CHECK | 集成（`//evil.example`、`/\evil.example` 被存下） |
| 行级安全 | 去掉表的 RLS | 集成（没有租户的连接看到了行） |
| 每成员 20 条的上限 | 不限 | 集成 |
| 过期的清掉 | 不清 | 集成 |
| 错误只来自固定的码 | 原样传 reason；把桥未知的码与 reason 拼进消息 | `TestWhatTheMemberIsToldComesFromFixedCodesOnly`（两个方向） |
| 日志里没有 state、code | 记 `state`、`code`；记授权地址 | `TestNeitherCodeNorStateNorTokensAreEverLogged`、`TestTheWholeConnectThroughTheHTTPSurface`；地址：`TestTheBrowserIsSentOnlyToAnHTTPS…` |
| 用换来的令牌调桥 | 用成员自己的令牌 | 12 个（桥替身对非"为桥的受众换来的令牌"回 401） |
| 文档的 `client_id` 对得上 | 不比较 | `TestClientDocumentIsServedOnlyUnderItsOwnClientID`、`TestClientMetadataDocumentsArePublicAndOnlyAtTheirOwnAddress` |
| 文档大小有界 | 上限 64 MiB | `TestClientDocumentIsServedOnlyUnderItsOwnClientID`（`big`） |
| 文档的 id 过模式 | 不检查 | `TestClientMetadataDocumentsArePublic…`（桥被问到了坏 id） |
| 文档有缓存 | 不缓存 | `TestClientDocumentIsCachedBrieflyAndAMissLess` |
| 文档后面没有东西 | 接受尾部 | `TestClientDocumentIsServedOnlyUnderItsOwnClientID`（`garbage`） |
| 文档重新编码 | 原样发桥的字节 | 同上（`duplicate`） |
| 文档的路由 | 不要 `.json` 后缀；内容类型 text/html | `TestClientMetadataDocumentsArePublic…`（两个方向） |
| 列表再校验 | 不查 id；不查状态；`reason` 不限于重新授权；标题不清理 | `TestListShowsWhatTheBridgeReportsChecked`（四个各一次） |
| 断开的 id 校验、评审标志 | 不校验；忽略 `reviewer`；记录里不存 `reviewer` | `TestDisconnect`、`TestConnectReviewerAccount`、`TestTheCallbackPasses…` |
| 回调页不缓存 | 去掉 `no-store` | `TestTheWholeConnectThroughTheHTTPSurface` |
| 请求正文封闭 | 回调、开始连接的正文接受多余字段 | `TestTheWholeConnectThroughTheHTTPSurface`（各一次） |
| 设置 | `auth` 不限于 exchange；publicUrl 可以是 http；publicUrl 可以有路径 | `TestLoadConnections`（各一次） |
| 契约的返回路径格式 | 去掉 schema 里的 pattern | `TestContractRejectsWhatTheConnectionsCheckRefuses` |
| 壳：返回路径（`isLocalPath`）各层 | 第二个斜杠与主机（一起）；反斜杠与非 ASCII；解码后的路径；回调页 | `connections.test.ts` 的 `isLocalPath`、`ConnectionCallback.test.tsx` 的"never goes to a return path…" |
| 壳：授权地址 | 任何协议；用户信息 | `connections.test.ts`、`Connections.test.tsx` 的"does not follow an address…" |
| 壳：只显示固定的话 | 显示服务端的 message（reason 处；未知码处）；原型键当 reason | `connections.test.ts`（三个）、`ConnectionCallback.test.tsx`（两个）、`Connections.test.tsx` |
| 壳：重定向跨登录保存 | 不存；不过期；没有参数也算 | `connections.test.ts`（各一次） |
| 壳：回调只交一次 | 去掉 once 保护；用后不删 | `ConnectionCallback.test.tsx`（StrictMode 下两次）、"App at the OAuth callback" |
| 壳：地址栏里没有授权码 | 不 `replaceState` | `ConnectionCallback.test.tsx`（`window.location.search`） |
| 壳：返回路径再检查 | 不检查 | `ConnectionCallback.test.tsx`（`https://evil.example/`…） |
| 壳：事件的 id | id 模式放开；任何值都读；不要 `toolCallId` 也造一步 | `events.test.ts`、`ConnectionPrompt.test.tsx` |
| 壳：事件的其余字段 | 整个 value 存进那一步 | `events.test.ts`（`phish` 在序列化里） |
| 壳：链接由 id 生成 | `connectionPath` 不检查 id | `connections.test.ts` |
| 壳：提示只来自事件 | 工具结果里有"connection"也出提示 | `ConnectionPrompt.test.tsx`（"a tool result that says…"） |
| 壳：功能关闭时没有按钮 | 总是有按钮 | `ConnectionPrompt.test.tsx` |
| 页：断开先确认 | 不确认 | `Connections.test.tsx`（两个） |
| 页：评审账号只在桥报告时出现；断开的是评审账号 | 总显示；断开调成员自己的 | `Connections.test.tsx` |
| 页：连接的返回路径是它自己的页面 | 不传 | `Connections.test.tsx`（两个） |
| 页：标题是文字 | `dangerouslySetInnerHTML` | `Connections.test.tsx`（"never as markup"） |
| 页：重新授权的原因 | 不显示 | `Connections.test.tsx` |
| 导航只在功能开启时 | 总显示 | `Connections.test.tsx`（App 两个） |

**没有被测试发现的拿掉**：对话页的 `onOpenConnection` 只在功能开启时传（"功能关闭时给对话页一个去页面的办法"）——拿掉它测试仍然通过，因为没有一个 App 级别的测试同时有对话与该事件；后果只是功能关闭的工作空间里（HOST 本来就不会发这个事件）多一个按钮。另一层冗余：回调里空 `state`的检查在实现里去掉了，它与"找不到记录"是同一个结果（空串的哈希从来不会被记录）。

**验证**：`go test -race ./...`（含 `TestConnectedServicesOnPostgres`：真实 PostgreSQL 上另一个成员、另一个租户同名的成员与管理员都拿不到 bob 的待完成连接，第二次使用、过期、行级安全、CHECK、上限）；`npm run typecheck`、`npm test`（95 个）；`vite build`；用真实的二进制在 PostgreSQL 上起服务、配置 `targets.connections`，看 `/v1/me`、文档路由、桥不可用时的回答与日志。**没跑**：平台的验收（compose、kind；桥那边还没有评审账号的路由，见下），真实浏览器冒烟（`tests/browser/shell.smoke.mjs`），真实的第三方。

**没有做的 / 不清楚的**
- **桥的评审账号路由还没有**：桥的 `internal/api`（0c6ca75）没有 `reviewer` 字段、`…/reviewer/authorization`、`…/reviewer/grant`。这里按任务书写的形状实现。回调用的是同一条 `…/callback`（由 `state` 决定是哪个账号），这是我的假设，要与桥核对。
- **`Principal.Subject` 与桥的 `sub`**：`IDP_WORKSPACE_SUBJECT_CLAIM` 配成别的声明时，Workspace 的待完成连接按那个主体，桥按令牌的 `sub`。两边各自一致，桥再核对一次，不会出错，但审计里的主体是 Workspace 的。
- **NetworkPolicy 与 Keycloak**：没改 `deploy/kubernetes`（功能默认关闭，不该放开出口）；要开时按上表加出口，并让 Keycloak 允许 `idp-workspace` 客户端为桥的受众换令牌。
- **提示不进历史**：重新打开旧对话不再显示"需要先连接"（事件不在线程消息里）。
- **契约的发布副本**：`idp-contracts/idp.telos.workspace/1.4.0/`、`registry.json`、CHANGELOG 由平台一侧搬（规则 1：副本必须逐字节相同）。
- **不暂停运行**（计划选择点 3）；服务级凭据与企业身份断言不在这一期。

## 25. D31：EII 的生成式界面接入 Workspace 的规则（2026-11-25 决策人裁定；只是规则，Workspace 里还没有 EII 的代码）

起因：idp-eii 的方案（idp-eii `docs/adr/ADR-JV08-008-platform-integration-design.md`）把 EII 的后端放进 HOST（idp-host D63），前端放进 Workspace。它用 EII 的 `packages/renderer-react` 和 `integrations/workspace/client.ts` 做一个生成式界面组件，经 BFF 调 HOST 的 `/api/eii/v1/*`。方案里写着"需负责人定"的事项，由决策人按维护方的意见裁定如下。方案对 Workspace 接缝的描述已对照 `7e9411d` 核实。

| # | 决策 | 理由 |
|---|---|---|
| D31-1 | **BFF 转发**（采纳方案）：在成员路由 `/v1/workspaces/{ws}/` 之下新增到 HOST `/api/eii/v1/*` 的转发，用现有的令牌交换（`internal/dispatch`，RFC 8693）换出以 HOST 为受众的令牌，流式响应原样透传。浏览器不直接访问 HOST，也不直接访问任何数据库。 | 与 Workspace 现有的调用 HOST 的方式相同：成员身份经交换传到 HOST，HOST 按自己的规则授权（idp-host D63）。 |
| D31-2 | **不用 iframe，CSP 不改**（采纳方案）：EII 的组件编进壳里，壳的 `script-src 'self'` 不变。挂载、卸载、取消、切换账号时的清理由壳负责。**同时附一条条件**：生成式界面只按一份固定的组件目录渲染经过校验的数据；模型的输出不能变成 HTML 或脚本，不用 `dangerouslySetInnerHTML`，不 `eval`，不按模型给的地址加载代码或样式。 | 不用 iframe，EII 的代码就和壳同源、同权限运行，与第三方应用走 `AppFrame` 沙箱 iframe（D5）不同。所以它能渲染什么，必须由代码里的组件目录决定，不能由模型的输出决定。这也和 EII 自己的约定一致：不新造通用的界面 DSL。 |
| D31-3 | **前端包怎么进 Workspace**：合并进 main 的版本以钉住版本、lockfile 带完整性校验的方式引入，不用路径依赖。隔离分支上可以暂时用路径依赖。 | 构建要可重现，依赖要可审计。Workspace 的构建产物进 BOM，路径依赖会让同一个提交在不同机器上构建出不同的东西。 |
| D31-4 | **界面放在会话里还是放在单独的面板**：**未定**，属于产品决定，由决策人另行裁定。 | |
| D31-5 | **合并前要过的检查**：EII 的 TypeScript 源码在 Workspace 的配置下（TypeScript 5.9.3、`verbatimModuleSyntax`、`allowImportingTsExtensions`，React 19.3.1）通过类型检查与构建；jsdom 单元测试；真实浏览器经真实网络的 SSE 测试（挂载、取消、切换账号后无残留的流与状态）。 | 方案自己把"能否通过类型检查和构建"列为待验证；浏览器里的清理问题只有真实浏览器能发现。 |
| D31-6 | **生成式界面分三层推进（2026-11-25 决策人）**：第 1 层，智能体的结果用固定目录里的组件呈现（表格、卡片、图），绑上数据，不再只回一段文字；第 2 层，用交互界面向人要输入、要确认（缺参数时的表单、审批或确认卡片、选择器）。这两层是 Workspace 的平台能力，按计划做，不等价值实验，知识库的引用、审批卡片也用同一套机制。第 3 层，模型按每个问题现场拼出一整套界面，由 EII 的价值实验决定走多远。 | 第 1、2 层是业界共识的方向，风险低，对智能体最关键的人在回路体验就落在第 2 层上。第 3 层可能很惊艳，也可能每次长得不一样、让人困惑，可靠性也还不够，所以投入多少要看实验结果。 |

**合作方式**：与 idp-host D63 相同。EII 的实施方只在独立目录的 git worktree 上工作；合并由 Workspace 维护方做，合并前先在当时的 main 上重新整理，再跑平台的完整验收。转交给实施方的说明在平台仓库 `.local/eii-integration-review-2026-11-25.md`，这个目录不进 git。

## 26. D32：运行的知识来源与网页来源合成一个引用列表（2026-12-01 决策人委托维护方决定，配合 idp-host D70 到 D100，契约 idp.telos.host 1.13.0）

起因：idp-host 1.13.0 把回答里的 `[n]` 改成整个线程唯一的编号：知识与网页共用一个计数器（D70），运行的 `AgentRun` 多了知识来源 `knowledgeSources`（D73、D75）、`unlistedCitations`（D74：线程里给过、但不在这次运行列表里的编号）和网页来源的 `webN`（idp-web 自己的编号，只供核对）。以前跟随者只读网页来源，知识来源没有地址，会被 D29-2 整条丢掉。**决策人委托维护方决定**，下面是维护方的决定。

| # | 决策 | 理由 |
|---|---|---|
| D32-1 | **钉住的 HOST 契约升到 1.13.0**：`tests/contracts/idp.telos.host/1.13.0/` 与 idp-host `api/contracts`（main 849b17f 时）逐字节相同（1.11.0 的副本由 git 改名而来）；钉住测试（`TestHostContractPin`、`TestWhatIdpHostsContractAllowsOfASourceTheFollowerKeeps`）按 1.13.0 比对：`RunSource` 与 `KnowledgeSource` 的每个字段 Workspace 都读、都在契约里，范围（`n` 最大 999999、标题 300、`documentId` 128、`where` 1000、`source` 64、两个编号列表的上限）与契约一致，契约自己的示例（含知识来源与 `unlistedCitations`）经跟随者原样通过。**升级顺序仍是先 HOST 后 Workspace**；旧形状（1.12.0，没有新字段）照常读 | 不比 HOST 更严也不更松（D29-2 的做法） |
| D32-2 | **跟随者读三个列表加一个字段，各自再校验。** `workspace.ParseRunSources`（网页，多读 `webN`，须是 1 到 999999 的整数，否则该条无效）、`ParseKnowledgeSources`（`n` 同上；`title` 必须是字符串并按 D29-2 清理、300 字；`documentId` 必须是 1 到 128 字符、无空白与控制与格式字符的字符串，否则整条丢；`where`、`source` 是可选字符串，同样清理，分别截到 1000、64 个字符；`cited` 同 D29；同一个 `n` 留第一条，按 `n` 升序，至多 100 条）、`ParseUnlistedCitations`（1 到 999999 的整数，去重、升序、至多 100 个）。`unverifiedCitations` 的上界也随契约从 999 放到 999999。四者任一非空，事项就带来源；**一个只读过知识库的运行也有来源** | 知识来源的标题、位置、来源名来自文档，与网页标题一样是不可信的文字；文档 id 不显示，但以后要拿它去打开文档，所以此刻就要求它是个干净的 id |
| D32-3 | **事项上多两个可选字段，迁移 0008**：`knowledge_sources jsonb`（1 到 100 项）、`unlisted_citations integer[]`（1 到 100 个），都可为 NULL；`InboxItem` 增 `knowledgeSources`、`unlistedCitations`，`RunSource` 增 `webN`。存储层 `PutItem` 用 `ValidRunEvidence` 再检查一遍；`POST /inbox/items` 的生产者仍写不了它们（`json:"-"`）。可见规则、行级安全不变 | 与 D29-3 同一套做法；两列分开存，旧行不动 |
| D32-4 | **Workspace 契约升到 1.5.0（只做新增）**：`KnowledgeSource` 新定义（封闭）、`InboxItem` 的两个新字段、`RunSource.webN`；`n` 与引用编号的上界改成 999999 | 旧的消费者忽略新字段 |
| D32-5 | **同一个 `n` 出现在两个列表里：HOST 的错，不猜。** Workspace 两个列表都照存（存储层只要求每个列表内唯一升序），页面合并时那个编号只显示一条，标"编号冲突"，**不显示其中任何一个来源的标题与地址**，并写明不要依据它行事 | 到底是哪一个，Workspace 无从知道；挑一个展示就是替 HOST 猜，而且可能把成员引到错的来源 |
| D32-6 | **展示：共用组件 `RunSources`（`apps/web/src/Sources.tsx`），属性是三个列表加无法核对的编号**：`sources`、`knowledgeSources`、`unverified`、`unlisted`。不依赖对话页，别处（以后的对话层、知识管理页）可以直接用。`mergeSources` 按 `n` 合并，引用过的在前，各组按 `n`。网页来源的显示不变，另加"网页"标记；知识来源显示标题、"位置："（`where`；为空时写"文档内位置未标明"）、"来源："（`source`），标"知识库"，**没有链接**——打开文档随知识管理页（KB5），文档 id 也不显示。标记是文字，不只靠颜色。结构：`<section aria-label="来源">` 里一个 `<ol>`，每项带 `data-kind`。每个字符串都是文本节点，经 `plainTitle` 去掉控制与双向字符，标题截到 300 字符、位置 1000、来源名 64（超长时以省略号结尾，一个来源填不满页面）；不用 HTML 或 Markdown | 编号与来源一一对应是这次升级的目的；位置是成员判断一条引用可不可信的主要线索 |
| D32-6a | **两种提示，并排出现时加一行说明。** `unverifiedCitations`："回答引用了 [7]，它不在这次运行的来源里：请先核对，再据此行事。"（文字与 D29-5 相同，`role="note"`）；`unlistedCitations`（类 `notice mild`，虚线边框，较轻）："回答引用了 [5]：这个编号在这个对话里确实给过（例如上一次运行），但不在这次运行的来源列表里。不是编造的，请核对它指向的来源。"。两种都有时，其间一行说明：没有任何来源的是编造的，请核对的是给过但不在这次列表里 | 二者的处置不同：前者很可能是模型编的，后者多半是真的、只是这次的列表里没有；混成一种提示，成员要么对真来源起疑，要么对编造的放松 |
| D32-7 | **落点**：事项（收件箱）里 `RunSources` 的位置不变，来源事件到来时事项更新，页面随事项的 SSE 更新。对话页（D22）不显示来源，这一步**不重构对话层**：对话层怎么放它另行决定 | 对话层的结构有待决定（D34 已决定：对话页显示来源，并给回答里的 [n] 加标记） |

**拿掉一个控制、看测试失败**（每一项在实现里拿掉一次，跑下列测试，失败后恢复；2026-12-01 逐项跑过）

| 控制 | 拿掉的东西 | 失败的测试 |
|---|---|---|
| 知识标题清理（D32-2） | `k.Title = title`（不清理） | `TestKnowledgeTextIsCleanedAndCutAndANumberGivenTwiceKeepsTheFirst` |
| 位置清理与截断 | `k.Where = w` | 同上 |
| 文档 id 检查 | `validDocumentID` 不起作用 | `TestEachKindOfInvalidKnowledgeSourceIsDroppedAndTheOthersStay` |
| 跟随者读知识来源 | 不调 `ParseKnowledgeSources` | `TestTheFollowerKeepsAll113ListsAndAKnowledgeOnlyRunHasSources`、`TestTheItemOfA113RunCarriesAllItsLists` |
| 跟随者读 `unlistedCitations` | 不调 `ParseUnlistedCitations` | 同上两个 |
| `webN` | 解析不读它 | `TestARunOf113WithAllThreeListsIsKeptWholeAndEachListIsOrdered`、`TestWhatIdpHostsContractAllowsOfASourceTheFollowerKeeps`、跟随者用例 |
| 存储层对知识来源的检查（D32-3） | `ValidRunEvidence` 不查知识来源 | `TestTheStoreCheckAlsoRefusesWhatTheFollowerWouldNotKeepOfKnowledgeAndUnlisted`、`TestContractAndGoAgreeOnWhatARunSourceIs` |
| 冲突不猜（D32-5） | 知识来源让位给网页来源 | `Sources.test.tsx` 的 `mergeSources` 冲突用例、"shows an n in both lists once, flagged…" |
| 引用过的在前 | 只按 `n` 排 | `Sources.test.tsx` 三个用例（合并顺序、知识库单列、混合） |
| 截断（页面） | `clip` 不截 | `Sources.test.tsx` 的 hostile 知识来源用例（2000 字符） |
| 位置清理（页面） | `where` 不过 `plainTitle` | 同上 |
| 来源名清理（页面） | `source` 不过 `plainTitle` | 同上 |
| 两种提示分开 | 不可信与待核对用同一个类 | "shows unverified and unlisted … two different notices"、收件箱的接线用例 |
| 知识库标记 | 去掉"知识库"字样 | "shows a knowledge-only run…" |
| 知识来源没有链接 | 加一个 `<a>` | "shows a knowledge-only run…"、hostile 知识来源用例 |
| 位置为空的说法 | 去掉"文档内位置未标明" | "keeps an empty where honest…" |

**写测试的顺序**：Go 与页面的测试都先于实现写好，但没有先在没有实现的树上跑出红来再写实现（实现与测试在同一个工作区里先后写成，测试第一次运行时实现已在）；上表的"拿掉一个控制"是事后补的、逐项跑过的反向验证。

**验证**：`make test`（`go vet`、`go test -race ./...`）；`apps/web` 的 `vitest run`（109 个）与 `tsc`；`vite build`；PostgreSQL 上的集成测试（`tests/integration`，只起一个 PostgreSQL，没有起 RustFS，所以 `objects_test.go` 的对象存储用例跳过）：`run-sources` 用例里加了知识来源与 `unlistedCitations` 的存取与"没有就没有这两个字段"。

**没有做的**
- **知识来源没有链接**：打开文档随知识管理页（KB5）；那时再决定地址的形状，`documentId` 已经存好。
- **不显示 `webN`**：它只供核对。
- **对话页不显示来源**，也没有在对话里随来源事件实时更新：这一步只在事项里；对话层怎么放 `RunSources` 待决定。
- **没有跑真实浏览器冒烟**：检查在 jsdom 里做。
- **`unlistedCitations` 不尝试指出它指向哪个来源**：HOST 只说"线程里给过"，Workspace 没有别的运行的来源列表可查。

## 27. D33：界面的统一策略（2026-12-01 决策人裁定）

依据：平台路线图"Workspace 的统一界面策略"一行（"我出方案，你定"）；2026-12-01 的可行性实测（临时工程，React 19.3、Vite 7.3，与本仓库同版本；壳的 CSP 原样，真实无头 Chromium 下验证）。

| # | 决定 | 理由（实测） |
|---|---|---|
| D33-1 | **对话层继续手写**（`apps/web/src/Conversations.tsx`、`agent/events.ts`、`agent/markdown.tsx`），不引入 assistant-ui | assistant-ui（MIT，0.x、约每周一版）只替换线程与输入框的外壳；确认卡、连接提示、附件、来源、上下文与用量块、决定之后接着跟运行，仍然都是我们自己的逻辑。代价是 gzip 后多 150 kB（壳现在一共 98 kB）、生产依赖 92 个（加 Markdown 共 176 个）；它的 AG-UI 适配器要自己驱动一个 `HttpAgent`，与我们"先建运行、再跟事件、停在决定上再接着跟"的转发对不上；表格要额外的插件；不配置时 Markdown 会渲染远程图片。CSP 上它没有问题（无 eval、无内联脚本、无外部请求） |
| D33-2 | **EII 的 A2UI 界面用官方渲染器 `@a2ui/react`**（Google 维护，Apache-2.0），只认 EII 的固定目录，严格校验，按需加载 | 实测：用 EII 生成的目录（`catalog/a2ui-catalog.v1.json`）建 `Catalog`、`STRICT_VALIDATION`、只允许四种消息，未知组件（`Iframe`）报 `VALIDATION_FAILED`、未知目录报 `CATALOG_NOT_FOUND`，都不渲染；运行时不取任何远程资源；无头 Chromium 下零 CSP 违规。gzip 后多 85 kB，作为单独的块只在出现界面时加载，不加大基础壳。版本钉在发布满两周的一版（0.x，变化频繁；EII 的试验代码钉 0.16.1）；基础目录的 Markdown 与 DOMPurify 路径不用，用到时另审 |
| D33-3 | **第三方 MCP Apps 与第三方应用放在我们自己的沙箱 iframe（AppFrame）** | 隔离由我们控制；不用 assistant-ui 自带的那套 |
| D33-4 | **引用列表是共用组件**（D32 的 `RunSources`），对话页与知识页都用它；回答里的 `[n]` 由我们自己的 Markdown 渲染成指向列表的标记 | 手写的 Markdown 不产生 HTML、没有依赖树，能直接做 |
| D33-5 | **什么时候再评估 assistant-ui**：对话需要分支、改写历史消息、语音等更重的交互时，或者它到 1.0 时 | 现在的收益不抵依赖与变动的代价 |

## 28. D34：对话页显示来源，回答里的 [n] 成为指向来源的标记（2026-12-01 决策人委托维护方决定，兑现 D32-7 与 D33-4 留下的部分）

起因：D32 做了共用的 `RunSources`，但只放在收件箱；对话页（成员实际读答案的地方）没有来源，回答里的 `[3]` 只是三个字符。**决策人委托维护方决定**，下面是维护方的决定。没有改 Go，没有新依赖，没有新接口。

| # | 决策 | 理由 |
|---|---|---|
| D34-1 | **对话页在每个答案下面显示 `RunSources`，两条来路**：实时——`applyEvent` 读 `idp.host/run.sources`（运行结束时一次，在 `RUN_FINISHED` 之前），存在回合的 `evidence`；历史——重建线程时，每个回合用它那次运行的表示（`GET …/threads/{id}/runs` 本来就取，且按 idp-host D49/D75 带 `sources`、`knowledgeSources`、`unverifiedCitations`、`unlistedCitations`），经 `turnsFromMessages` → `turnOf` 放进 `evidence`。**没有新增请求**；Workspace 的转发是 JSON 直通，不用改。收件箱（`Inbox.tsx`）不动 | 实时与历史走同一个读入函数 `readEvidence`，两处看到的一样 |
| D34-2 | **读入时再校验**（`readEvidence`）：来源须是对象，`n` 为 1 到 999999 的整数，网页来源要有字符串的 `title`、`url`，知识来源要有字符串的 `title`、`documentId`，其余可选字段非字符串则丢；每个列表至多 100 条，编号列表去重、升序、至多 100 个；四个列表都空则回合没有 `evidence`。事件与运行表示的内容都不被信任成组件可以直接用的形状（`safeLink` 对非字符串会抛错） | 一个坏的事件不能让对话页崩溃 |
| D34-3 | **标记的文法与 idp-host D49 一致**：`[n]`、`[n, m]`（每个数一个标记，`[1][2]` 是两个）；数字无前导零、至多六位；**紧贴 ASCII 字母、数字、下划线的**（`array[3]`、`2024[3]`）只在这次运行的列表里确有这个号时才算，否则是普通文字；**紧贴 CJK 的**（`文档[3]`）照常算；`[n](…)`（Markdown 链接）与 `[文字][n]`（引用式链接）不算；行内代码与围栏代码里的不算（它们本来就是代码元素，不经过这条路）；`⟦n⟧`（HOST 对不可信文字里的方括号数字的改写）、`[1.5]`、`[3 apples]`、`[1-3]`、`[01]` 不是标记，保持文字。**不在任何列表、也不在两个提示列表里的数字：三位以内当"没有来源"的警告标记，超过三位数不算引用**（与 HOST 一致：年份 `[2026]` 不明确是引用） | 一个页面与 HOST 对"哪个 `[n]` 是引用"的看法不同，成员看到的就和核对结果对不上 |
| D34-4 | **没有引用信息的运行不做标记**：`citeInfo` 在三个列表都空时返回 null，`Markdown` 不收到它，`[3]` 只是文字。这是 D49-8：没有对外工具、没有来源的运行，HOST 不检查，回答里的方括号数字不是引用 | 否则普通回答里的 `array[0]` 之类会被标成警告 |
| D34-5 | **三种状态，样式与可访问名都不同，且不只靠颜色**：(a) 在这次运行的列表里：`<a href="#src-<运行>-<n>">`，类 `cite-listed`，普通样式，可访问名 `[n] 来源标题`（标题经 `plainTitle` 去掉控制与双向字符、折叠空白、截到 80 字符；标题为空时写"网页来源"或"知识库来源"）；(b) 在 `unlistedCitations`：`<span role="note">`，类 `cite-unlisted`，虚线框，"请核对"，**不是链接**；(c) 在 `unverifiedCitations` 或哪个列表都没有：`<span role="note">`，类 `cite-unverified`，实线框加底色，"没有任何来源：请先核对，不要据此行事"，**不是链接**——指向不存在的条目的链接就是假装它有出处。(d) 同一个 `n` 在两个列表里（D32-5 的冲突）：链到那条标了冲突的条目，类 `cite-conflict`，可访问名不含任何一个标题。每个标记带 `data-cite`（号）与 `data-status` | 与 D32-6a 同样的区分：编造的与"给过但不在这次列表里"的处置不同 |
| D34-6 | **点标记：滚到条目并聚焦它，只用 React 的处理函数**：`onClick` 里 `preventDefault`（页面地址不变，壳不是哈希路由），`focusEntry(id)` 找到条目，列表折叠时先展开，`scrollIntoView({block:'nearest'})`，`focus()`。条目（`RunSources` 的 `anchor` 属性给了运行号时）是 `<li id tabIndex=-1>`；id 是 `src-<运行号，非 \w- 的字符换成 _>-<n>`，每个运行一套，一页上有多个回答也不会撞。没有内联 HTML、没有内联脚本，CSP `script-src 'self'` 不受影响。`href` 仍写着，让辅助技术把它当作"页内跳转"。`RunSources` 不给 `anchor` 时（收件箱）没有 id、没有焦点目标，行为同前 | |
| D34-7 | **每个字符串仍只是文本，Markdown 渲染器仍不产生原始 HTML**：标记是 React 元素，号与可访问名都来自已校验的数字与 `plainTitle`；标题里的 `"><img onerror=…>` 只出现在 `aria-label` 的文字里 | |
| D34-8 | **`plainTitle` 先去控制与格式字符、再折叠空白**（以前是反过来，被去掉的字符两旁的空白会连成两个空格）。顺手：对 Inbox 的显示只有"不再出现双空格"这一个变化 | 可访问名里不要双空格 |
| D34-9 | **取舍**：`[1, 2]` 显示成 `[1][2]` 两个相邻标记（每个数各有各的目标与可访问名），复制出来的文字少一个逗号；成员在回答流式输出时看不到标记（来源事件在运行结束时才来，D49-9），结束后一次出现；失败、取消的运行没有 `run.sources` 事件，但历史里它们的表示若带来源就照样显示（**后两句已由 D84 改掉**：运行中就有标记；失败、取消的运行两处都写"尚未核对"） | 标记的意义取决于核对的结果，核对在运行结束时做 |

**拿掉一个控制、看测试失败**（每一项在实现里拿掉一次，跑 `vitest run`，记下失败的测试，恢复；2026-12-01 逐项自己跑过，全部由文件 `apps/web/test/citations.test.tsx`、`events.test.ts`、`Conversations.test.tsx` 抓住）

| 控制 | 拿掉的东西 | 失败的测试数 / 抓住它的用例 |
|---|---|---|
| 紧贴字母数字的规则（D34-3） | `glued` 恒为假 | 3：`counts a number glued to CJK text, not one glued to an ASCII letter…`、`counts a glued number when the run's own lists hold…`、对话页的实时用例（`array[3]`） |
| 三种状态分开（D34-5） | 请核对的标记用"没有来源"的状态 | 2：`an unlisted number is a "please check" mark…`、`the three kinds have different classes` |
| 不假装链接（D34-5） | 所有标记都做成 `<a>` | 2：`an unlisted number…`、`an unverified number, and a number in no list at all…` |
| 三位数以上的未知数不算（D34-3） | 一律算警告标记 | 1：`reads numbers up to 999999 and not beyond` |
| `[n](…)` 不算 | 去掉对 `(` 的检查 | 1：`leaves what is not a plain number alone…` |
| `[文字][n]` 不算 | 去掉 `followsNumericMark` 的检查 | 同上 |
| 代码里的 `[n]` | 行内代码也过 `withMarks` | 1：`keeps [n] inside inline code and fenced code…` |
| 没有引用信息不做标记（D34-4） | `citeInfo` 不返回 null | 1：`has no citation info for a run whose lists are empty…` |
| 可访问名的清理（D34-5） | 标题不过 `plainTitle` | 2：`strips control and bidirectional characters…`、`says "web" or "knowledge base" when a source has no title` |
| 可访问名截断 | 80 改成 100000 | 1：`strips control and bidirectional characters, collapses space, and cuts a long title` |
| 无标题的说法 | 去掉"网页来源/知识库来源"的后备 | 1：`says "web" or "knowledge base"…` |
| 冲突不点名（D34-5d） | 冲突的标记用其中一个来源的标题 | 1：`a number in both lists is a conflict…` |
| 点击不改地址（D34-6） | 不 `preventDefault` | 1：`goes to the entry of the same run and number…` |
| 折叠的列表先展开 | 不展开 | 1：`opens a collapsed list first…` |
| 聚焦条目 | 不 `focus()` | 2：同上两个 |
| 条目的锚点 | `<li>` 不带 id | 3：`goes to the entry…`、`opens a collapsed list first…`、对话页实时用例 |
| 锚点按运行区分 | id 不含运行号 | 1：`goes to the entry of the same run and number…`（两个运行的 `[2]`） |
| 锚点的安全字符 | 运行号原样进 id | 1：`makes an id safe whatever the run id says` |
| 实时事件（D34-1） | `applyEvent` 不读 `run.sources` | 3：`puts the run's lists on the turn…`、`reads an event of the older shape…`、对话页实时用例 |
| 读入时的校验（D34-2） | 不查来源的形状 | 1：`reads an event of the older shape … drops what is not a source` |
| 编号范围 | 不查 1 到 999999 | 1：同上 |
| 历史重建（D34-1） | `turnOf` 不读运行的列表 | 2：`give each turn the lists of its own run`、对话页的历史用例 |
| 对话页显示列表 | 不渲染 `RunSources` | 2：对话页的实时与历史用例 |
| 答案里的标记 | `Markdown` 不收到 `cites` | 1：对话页实时用例 |

**写测试的顺序**：这一次测试先于实现，并且先在当前代码上跑出红来：当时新增的用例里 25 个失败（`citations.test.tsx` 20 个、`events.test.ts` 3 个、`Conversations.test.tsx` 的实时与历史 2 个），原因是 `citeInfo`、`entryId`、`evidence` 都还不存在。再加一个只有名字、没有行为的空桩（`citeInfo` 返回 null，`Markdown` 不变）重跑，剩 22 个失败；**那些仍然通过的是反例**：`⟦n⟧` 保持文字、代码里的 `[n]` 保持文字、`[1.5]` 等不是标记、没有引用信息就没有标记，加上"一个运行没有来源就没有列表"——它们在没有实现时本来成立，意义是实现之后不能变红，上表的"代码里的 `[n]`"、"`(`"、"引用式链接"、"没有引用信息"各行证明它们确实会抓住回归。"没有引用信息"一行是红绿之后发现该行没有用例才补的（`has no citation info for a run whose lists are empty…`），补完后 138 个全绿。

**验证**：`make test`；`apps/web`：`npm run typecheck`、`npm test`（vitest 138 个）、`vite build`。没有跑真实浏览器（jsdom 里不能验证滚动与焦点环的视觉，只验证了焦点落在哪个元素、`scrollIntoView` 被调用）。

**平台验收要在浏览器里查的**（经浏览器面对的转发，不绕过它）：一次同时用知识工具与网页工具的运行，回答里的 `[n]` 是标记，点一个：页面滚到对应条目、该条目有焦点环、地址栏不变；刷新页面、重新打开这个对话，来源与标记仍在；追问一次，第二个回答里引用上一次运行给过的号显示为"请核对"（虚线），编一个号显示为警告（实线），都不是链接；回答里的 `array[3]` 与代码块里的 `[1]` 不是标记；用屏幕阅读器或可访问性树看标记的名字是来源标题。

**没有做的**
- **回答流式输出时没有标记**（见 D34-9）：要等 HOST 在运行中发增量来源事件（D49-9 说过需要时可以加），契约不受影响。（**已由 D84 做到**，没有等增量事件：页面在运行中读运行的表示。）
- **知识来源的条目仍没有链接**（D32 的 KB5）。
- **没有在真实浏览器里看样式**；颜色用壳的主题变量（`--accent`、`--warn`、`--bad`），深浅两套主题都有定义。

## 29. D35：知识库页面——"我的知识库"、知识库管理、文档页、引用的"打开"与"报错"、收件箱的"知识库报错"（2026-12-02 决策人委托维护方决定，兑现 D32 留下的"知识来源没有链接"和知识库计划 KB5 的 Workspace 一侧）

依据：平台仓库 `docs/adr/kb5-api.md`（CMI 与 Workspace 的约定，两边同时实施；CMI 一侧的补充说明在先，Workspace 一侧的补充说明在后）、`knowledge-base-plan.md` 第 8 节 KB5、本文 D21（记忆路由：成员本人的令牌）、D29（不可信文字）、D32 到 D34（引用列表 `RunSources`、标记）、D31（界面规则）。**决策人委托维护方决定**，下面是维护方的决定。契约 `idp.telos.workspace` 1.5.0 到 1.6.0，只做新增。没有改数据库，没有新依赖。

| # | 决策 | 理由 |
|---|---|---|
| D35-1 | **路由在 `/v1/knowledge/…`，不挂在工作区下，与"我的记忆"同用 `targets.cmi`，每次调用 CMI 都带成员本人的令牌（转发或令牌交换），不用服务凭证**：`GET /bases`、`GET/POST /documents`、`GET/DELETE /documents/{id}`、`PUT/GET /documents/{id}/original`、`POST /documents/{id}/ingest`、`GET /documents/{id}/outline`、`POST /documents/{id}/read`、`POST /documents/{id}/reports`、`POST /imports`、`GET /imports/{id}`、`GET /reports`、`POST /reports/{id}/resolve`。Workspace 不存任何文档、报错、导入的内容，也不写审计（CMI 自己审计）。没有 CMI 目标时 404 `NOT_CONFIGURED`，`/v1/me` 多一个 `knowledge`（与 `memory` 同值），壳据此不显示这些页面、也不发请求 | 谁能看、能写什么由 CMI 判定；Workspace 只是成员的代理 |
| D35-2 | **只放行已知的查询参数，不放行 `subject`**（列表：`knowledgeBase`、`status`、`docType`、`owner`、`reviewOverdue`、`limit`；报错：`status`、`knowledgeBase`、`assignedToMe`；导入：`knowledgeBase`、`pathPrefix`、`docType`、`validFrom`、`owner`、`reviewDue`、`entities`、`sensitivity`）；路径里的 id 必须是 `[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}`，否则 404，不问 CMI；"读一处"只带 `documentId`（路径给的）、`locator`（必须是对象）、固定的 `purpose` 与预算，不带 `scope`、`sources`；报错只收 `{where, text}` 两个字段（其他字段 400），并先查长度（`text` 1 到 2000、`where` 至多 1000 个字符） | 页面不能借 Workspace 去点名别的成员的个人库，也不能把 id 当路径去走别的接口 |
| D35-3 | **上传流式、超限在问 CMI 之前就拒**：`PUT …/original` 原件上限 50 MiB，`POST /imports` 的 zip 上限 256 MiB（CMI 一侧补充说明里的上限）。声明的长度（`Content-Length`）超限，413 `TOO_LARGE`，CMI 一次都没被问；没声明长度的，读到上限就截断，CMI 收到的是一个没传完的体（不会把超限的体当成完整的），成员得到 413。体从不进内存（`io.Reader` 直通 CMI 的请求）。没有 `Content-Type` 的原件 415，导入不是 zip 的媒体类型 415。上传与下载把读写期限放宽到 15 分钟（服务器的一般期限是一分钟）。大小的检查比 CMI 按类型的限额宽（CMI 对某些类型更严，自己说） | 上传不能把 Workspace 的内存吃光；超限的体不该一路传到 CMI 才发现 |
| D35-4 | **下载的响应头由 Workspace 自己设，不论 CMI 发了什么**：`Content-Disposition: attachment`（文件名清理成纯文本：去控制与双向字符、`/` 与 `\\` 换成下划线、至多 200 个字符）、`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`、`Cache-Control: private, no-store`；媒体类型只在 PDF、Office、Markdown、纯文本、PNG、JPEG、TIFF 里原样给，其余（html、svg、xml……）一律 `application/octet-stream`；CMI 的 `Set-Cookie` 等头不转。字节流式转发。成员看不到的文档，CMI 的 404 原样是 404，不带任何附件头 | 原件是不可信内容（约定第 3 条）；页面里只有下载，没有任何渲染原件的办法 |
| D35-5 | **CMI 的错误转述，不带 CMI 的内部**（`systemProblem`，`hostProblem` 现在是它的特例）：4xx 保留状态码、`error.code`（须是字母数字与 `_.-`，至多 64 个字符，否则写成 `HTTP_<状态码>`）与说明（去掉其中的网址与控制字符，截到 500 个字符）；5xx 一律"idp-cmi failed (状态码)"；401 说成 403（Workspace 的凭证被拒，不是成员的会话）；连不上说"idp-cmi is unreachable"。三种情况都不含 CMI 的地址 | 与 D22 对 idp-host 的做法一致；成员读到"什么被拒了"，不读到"拒的是哪台机器" |
| D35-6 | **"知识库管理"只给管得了某个库的成员**：`GET /v1/knowledge/bases` 用成员本人的令牌向 CMI 的 `GET /api/v1/knowledge/bases` 要它给这位成员看的库，Workspace 再筛：成员是 `managers.subjects` 之一、或持有 `managers.roles` 之一、或是 CMI 管理员（`cmi-admin`）的库；个人库（`personal-`、作用域 `subject`）与已归档的不在其中；显示名清理为纯文字；带上库的 `source`（CMI 要求文档的来源就是库的来源）。壳在 `me.knowledge` 为真时取一次，空表则不显示导航项。这只是页面的选择：写是否被接受仍由 CMI 决定（一个直接走接口的成员被 CMI 拒） | 约定要求"显示我能管理的库"，而 CMI 没有只给成员其可管理的库的接口；CMI 若加一个，这里改成直接转发 |
| D35-7 | **契约 1.6.0 只做新增**：`KnowledgeBase`（`name`、`displayName`、`scope`、可选 `source`）与根级的 `KnowledgeBaseList`。文档、报错、导入是 CMI 的对象（`idp.telos.cmi`），经 Workspace 的路由原样传过，不在这里重新定义；路由写在 `api/openapi.yaml`。`TestContract…` 的版本号、示例、闭合字段检查随之更新 | 沿用 D30 的做法：只为 Workspace 自己成形的对象开定义 |
| D35-8 | **"我的知识库"页**：个人库的文档表（标题、位置、版本、状态、转换进度、类别、生效日期、负责人、复核日期），有转换在进行时每 5 秒重读；**撤回**（先问）；**重新处理**只给 `ingest.state` 为 `failed` 或 `ingest.error` 为 `no_text` 的；上传三种：文件（多选）、文件夹（`<input type=file webkitdirectory>`，用 `webkitRelativePath`）、zip。列表向 CMI 要 `knowledgeBase=me`，收到后**自己也只留个人库的**（`personal-` 开头）；管理页同样自己再按库、状态、类别筛一遍，所以 CMI 暂不实现这些过滤也不会显示错 | 页面显示的必须是对的，不论 CMI 的过滤做到哪一步 |
| D35-9 | **文件夹上传：同时至多 3 个，每个文件一条结果，一个的失败只是它自己的失败**。每个文件：先 `POST /v1/knowledge/documents` 写一个等原件的版本（`awaitsOriginal`，`text` 写 `"placeholder"`），再 `PUT …/original`，媒体类型取文件的、浏览器没说就按扩展名；Markdown 与纯文本（没有转换）写自己的文字（至多 900 KiB，更大的在页面拒并说明）、不写 `awaitsOriginal`，再同样存原件。不是约定里的类型的文件（`.DS_Store`、视频……）标"跳过"，超过 50 MiB 的标"失败"，都不发。CMI 回 `duplicateOf` 的显示为"与 … 相同，只入一份"。路径经 `cleanPath`（去空段、`.`、`..`、控制与双向字符）后进 uri，**每段百分号编码**（uri 只能是可见 ASCII，与 CMI 对 zip 条目的写法一致，使一个文件不论走哪条路 uri 相同），显示时解码并清理（`readableUri`）；标题是文件名原样。一个文件写了版本而原件失败时，留下一个等原件的版本（CMI 一侧可在"重新处理"或撤回里处理），页面把这个文件标失败 | 约定第 2 条；先写版本再存原件是 CMI 现有的上传流程，约定要求"与普通上传完全相同" |
| D35-10 | **zip：交给 CMI 的导入任务，页面轮询条目**：`POST /v1/knowledge/imports`（`knowledgeBase` 个人库写 `me`，可填目录前缀与缺省元数据），然后每 1.5 秒 `GET /imports/{id}`，最多 800 次（约 20 分钟），`done` 或 `failed` 即停；连续 5 次请求失败也停并告诉成员；超过次数的说"导入还在进行，稍后在列表里查看"。每个条目显示它的路径（清理过）、"已入库"、"与 … 相同，只入一份"或失败原因 | CMI 在后台展开，成员要看到结果 |
| D35-11 | **元数据表单**：业务对象（`类型:编号`，逗号、分号或换行隔开，至多 32 个，同一个只算一次，类型以字母开头）、类别（至多 64 个字符）、生效日期、负责人（至多 128 个字符）、复核日期；日期必须是存在的日（`2026-02-30` 不行），复核日期不早于生效日期；类别与负责人不能含控制字符。有错时不上传，说是哪个字段。写在每个文档上（zip 走导入的查询参数） | 约定第 3 节第 3 条；在页面拦下比让 CMI 逐个拒好 |
| D35-12 | **文档页**：大纲（`label` 与块数）、点一处就用 `POST …/read` 读出那一处，**渲染为 `<pre>` 里的纯文字**（只保留换行与制表，其余控制与双向字符去掉）、原件**只有"下载原件"**（用成员的令牌取字节、存成文件，页面里没有 iframe、embed、object）、别名列表、"报错"（位置默认是当前打开的那一处，可清空；文字必填）。从引用列表的"打开"进来时按 `where` 找 `label` **相同**的大纲项并读出；找不到就只写"引用的位置：…，大纲里没有对应的一项"，**不猜**。标题、位置、别名、uri 一律 `plainTitle`/`readableUri` 后当文字显示 | 约定第 3 条（预览只给抽取的文字）；D29 |
| D35-13 | **引用列表**：`RunSources` 多一个可选属性 `knowledge`（`open(documentId, where)`、`report(documentId, where, text)`）；有它时每个知识来源有"打开"（到文档页的那一处）与"报错"（展开一个小表单：位置默认是 `where`，可改；文字必填；成功后写"已报错"，失败写原因并保留已写的字）。网页来源没有这两个按钮；`documentId` 不符合 id 的形状时也没有（它来自一次运行的记录，是不可信的）；`where` 先 `plainTitle` 再传。壳把它交给收件箱与对话页（对话页用 React 上下文，不改它的结构）；从对话页去文档页时，对话页保持挂载只是隐藏，返回后线程还在。没有 CMI 目标时没有这个属性，列表同 D32 | D32 说"打开文档属于知识页"；D33-4 引用列表是共用组件 |
| D35-14 | **收件箱的"知识库报错"一栏**：`knowledge` 为真时，每次显示向 CMI 要 `assignedToMe=true&status=open`，列出（标题、位置、文字、报告人、时间），可"打开文档"（到那一处）和"标为已处理"（带说明，成功后重读）；**Workspace 不存、不写别人的收件箱**。读不到时写"报错暂时无法读取"，不影响收件箱的其他部分。管理页同一个组件，向 CMI 要 `status=open&knowledgeBase=<库>` | 约定第 4 条 |
| D35-15 | **安全**：每个字符串（文件名、路径、标题、位置、别名、大纲、一处的文字、报错、导入的条目）都只当文本（React 文本节点），没有 `dangerouslySetInnerHTML`、`innerHTML`、iframe、embed、object、内联脚本、远程地址；文件名与路径进列表前过 `plainTitle`；原件从不在页面里打开；下载链接只指向 Workspace 自己的路由。壳的 CSP 没有改（`script-src 'self'`、`default-src 'self'`）。测试里有一个读源码的检查（`knowledgeSecurity.test.ts`），防止以后有人加上这些 | 约定第 7 条；D29 |
| D35-16 | **取舍**：文档页不进地址栏（刷新回到收件箱；与对话页同）；个人库的列表依赖 CMI 认 `knowledgeBase=me`（页面再滤一遍，但可能被 `limit` 挤掉旧文档）；个人库上传不写 `source`，依赖 CMI 取默认来源（见约定里 Workspace 一侧的补充说明第 1 条）；一个文件的原件失败会留下一个等原件的版本；`reviewOverdue` 只做列表过滤，"把复核到期的文档挡在包外"按约定不在这一期；管理页的负责人筛选只有"我负责的"（`owner=me`，CMI 只收这一个值） | 都是约定没有写死、或约定明说不做的地方 |

**写测试的顺序与红**：测试先于实现，先在没有实现的代码上跑出红，实现之后才变绿。Go 的 `knowledge_test.go`（23 个）对着一个按约定写的假 CMI（`knowledge_fake_test.go`：重复按 SHA-256 判定、导入、报错、大纲、读一处，只收成员本人的令牌，别的凭证一律 401）：当时 `TestKnowledgeCallsCarryTheMembersOwnToken`、`BehindATokenExchange…`、`NeedsASignedInMember…`、`WithoutATokenToForward…`、`ForwardsOnlyTheQueryItKnows` 五个失败，流式上传的用例因为路由不存在，客户端一直在写、服务器已回 404，一直挂到超时（100 秒）；契约的 `TestContractExamplesAreGeneratedAndValid` 与 `TestContractFieldsMatchGo` 在加上 `KnowledgeBase` 之前失败（`definition KnowledgeBase missing`）。前端 `apps/web/test/KnowledgeCitations.test.tsx` 的 9 个用例失败，`knowledge.test.ts`、`KnowledgeUpload.test.tsx`、`KnowledgeDocument.test.tsx`、`MyKnowledge.test.tsx` 四个文件因为模块还不存在而加载失败。之后依据 CMI 一侧的补充说明与读代码发现的问题，又按"先红后绿"补了：zip 上限 256 MiB（先得 202）、`knowledgeBase=me`、`owner=me`、管理页自己再筛、Markdown 与纯文本写自己的文字、uri 百分号编码与解码显示。**`knowledgeApi.test.ts` 与 `knowledgeSecurity.test.ts` 是实现之后才写的**，由下面的拿掉实验证明它们抓得住。

**拿掉一个控制、看测试失败**（每一项在实现里拿掉一次，跑对应的测试文件，记下失败的测试，恢复；2026-12-02 自己逐项跑过，Go 37 项、前端 66 项，共 103 项，最终每一项都至少被一个用例抓住；脚本在会话的临时目录，不在仓库里）。**第一遍有 9 项没被抓住，都补了测试后重跑才抓住**：上传声明超限在问 CMI 之前就拒（假 CMI 在读完体之后才记调用，来不及看见；改成一到就记）、下载文件名清理（补了 `…NameCannotClimbOrReorder`）、CMI 的 `code` 不合形状（补了一个用例）、个人库与已归档的库不在管理列表（假 CMI 里补了两个）、结果列表里的路径清理（补了含 `\u202e` 的路径）、大纲 label 清理（夹具里加了 `\u202e`）、原件存成文件（断言 `download` 与 `href`）、无权处理的人没有"标为已处理"（补了一个未处理的报错）、引用报错的位置默认值（那处代码有两处冗余，实验同时拿掉两处）。

Go（`internal/api/knowledge_test.go`，`go test ./internal/api -run Knowledge`）

| 控制 | 抓住它的用例（失败数：前两个） |
|---|---|
| the member's own token on every call (Open uses another credential) | 6：BasesAreTheOnesTheMemberManages；BehindATokenExchangeCallsWithTheExchangedToken |
| only known query parameters are forwarded | 2：ForwardsOnlyTheQueryItKnows；ImportStreamsAZipWithItsQuery |
| subject is not a filter of the list | 1：ForwardsOnlyTheQueryItKnows |
| import metadata is an allowlist | 1：ImportStreamsAZipWithItsQuery |
| an id is checked before it goes into a path | 1：IDsThatAreNotIDsNeverReachIdpCMI |
| an upload declared over 50 MiB is refused before idp-cmi | 2：ImportOverTheZipLimitIsRefusedBeforeIdpCMIHearsOfIt；UploadOverTheLimitIsRefusedBeforeIdpCMIHearsOfIt |
| an upload that turns out over the limit is cut | 1：UploadOverTheLimitIsRefusedBeforeIdpCMIHearsOfIt |
| the upload is streamed, not buffered | 1：UploadStreamsToIdpCMIWhileTheMemberIsStillSending |
| a media type is required for an original | 1：UploadWithoutAMediaTypeIsRefusedBeforeIdpCMIIsAsked |
| an import takes a zip only | 1：ImportStreamsAZipWithItsQuery |
| an import zip over 256 MiB is refused before idp-cmi | 1：ImportOverTheZipLimitIsRefusedBeforeIdpCMIHearsOfIt |
| download: Content-Security-Policy sandbox | 1：DownloadIsAlwaysAnAttachmentThatIsNeverRendered |
| download: nosniff | 1：DownloadIsAlwaysAnAttachmentThatIsNeverRendered |
| download: attachment | 2：DownloadIsAlwaysAnAttachmentThatIsNeverRendered；DownloadKeepsAFileNameButNotItsInjection |
| download: no media type that renders (html, svg) | 1：DownloadIsAlwaysAnAttachmentThatIsNeverRendered |
| download: the file name is cleaned | 1：DownloadNameCannotClimbOrReorder |
| a download 404 stays a 404 | 2：DownloadOfADocumentTheMemberCannotSeeIsA404；TellsIdpCMIsRefusalsWithoutItsInternals |
| addresses are removed from idp-cmi's messages | 1：TellsIdpCMIsRefusalsWithoutItsInternals |
| a 5xx is only "failed" | 1：TellsIdpCMIsRefusalsWithoutItsInternals |
| a 401 from idp-cmi is not the member's session | 1：TellsIdpCMIsRefusalsWithoutItsInternals |
| a code from idp-cmi is checked before it is passed on | 1：TellsIdpCMIsRefusalsWithoutItsInternals |
| bases: only those the member manages | 1：BasesAreTheOnesTheMemberManages |
| bases: a CMI administrator manages every base | 1：BasesAreTheOnesTheMemberManages |
| bases: a manager role counts | 1：BasesAreTheOnesTheMemberManages |
| bases: a personal base is not a managed one | 1：BasesAreTheOnesTheMemberManages |
| bases: the display name is cleaned | 1：BasesAreTheOnesTheMemberManages |
| bases: the source is passed | 1：BasesAreTheOnesTheMemberManages |
| read: the member's body names the place only | 1：ReadOfAPlaceAsksIdpCMIForExactlyThatPlace |
| read: a locator must be an object | 1：ReadOfAPlaceAsksIdpCMIForExactlyThatPlace |
| report: only where and text | 1：ReportReachesIdpCMIWithJustTheTwoFields |
| report: the lengths of the agreement | 1：ReportReachesIdpCMIWithJustTheTwoFields |
| report: a text is required | 1：ReportReachesIdpCMIWithJustTheTwoFields |
| download: the file name is cleaned | 1：DownloadNameCannotClimbOrReorder |
| a download 404 stays a 404 | 2：DownloadOfADocumentTheMemberCannotSeeIsA404；TellsIdpCMIsRefusalsWithoutItsInternals |
| a code from idp-cmi is checked before it is passed on | 1：TellsIdpCMIsRefusalsWithoutItsInternals |
| bases: a personal base is not a managed one | 1：BasesAreTheOnesTheMemberManages |
| bases: an archived base is not offered | 1：BasesAreTheOnesTheMemberManages |

前端（`apps/web/test/…`，`vitest run` 对应文件）

| 控制 | 抓住它的用例（失败数：前两个，名字缩略） |
|---|---|
| the folder queue runs at most 3 at a time | 2：runQueue > never runs more than three at once, and does run three；uploadFiles (a folder, a few files) > runs at most three uploads at a time |
| a queue goes on after one worker fails | 1：runQueue > goes on after a worker throws, and starts nothing once cancelled |
| a queue starts nothing once cancelled | 1：runQueue > goes on after a worker throws, and starts nothing once cancelled |
| a copy is shown as "same as …, stored once" | 2：KnowledgeUpload > has a folder picker that reads relative paths, and uploads a f；uploadFiles (a folder, a few files) > shows a copy as "same as …, stored once",  |
| a type the library does not take is skipped | 2：KnowledgeUpload > has a folder picker that reads relative paths, and uploads a f；uploadFiles (a folder, a few files) > skips what is not a type the library takes |
| a file over 50 MiB is not sent | 1：uploadFiles (a folder, a few files) > skips what is not a type the library takes |
| the path of a file is cleaned: no climbing, no empty segments | 1：uploadFiles (a folder, a few files) > cleans a hostile path: no climbing out, no |
| the path of a file is cleaned: control and bidirectional characters | 1：uploadFiles (a folder, a few files) > cleans a hostile path: no climbing out, no |
| a path is shown cleaned | 1：KnowledgeUpload > has a folder picker that reads relative paths, and uploads a f |
| metadata: a date must exist | 1：the metadata form > refuses a date that is not one, a review before the start, a |
| metadata: review not before the start | 2：KnowledgeUpload > sends the metadata the form holds, and does not upload anythin；the metadata form > refuses a date that is not one, a review before the start, a |
| metadata: business objects are type:id | 1：the metadata form > refuses business objects that are not type:id, too many of t |
| metadata: at most 32 business objects | 1：the metadata form > refuses business objects that are not type:id, too many of t |
| metadata: a business object is said once | 1：the metadata form > refuses business objects that are not type:id, too many of t |
| metadata: the type and the owner are plain text | 1：the metadata form > refuses business objects that are not type:id, too many of t |
| import polling stops when the job is done or failed | 3：KnowledgeUpload > sends a zip to the import job and lists its entries until the ；pollImport (a zip) > asks until the job is done and hands every state to the scr |
| import polling gives up after the most polls | 1：pollImport (a zip) > stops at failed, gives up after the most polls it was allow |
| import polling tells a request that keeps failing | 1：pollImport (a zip) > keeps asking through a failed request or two, then tells th |
| import polling stops when cancelled | 1：pollImport (a zip) > stops at failed, gives up after the most polls it was allow |
| a Markdown or text file is its own text | 1：uploadFiles (a folder, a few files) > writes a Markdown or text file with its ow |
| a text file over 900 KiB is told | 1：uploadFiles (a folder, a few files) > writes a Markdown or text file with its ow |
| a path is shown cleaned | 1：KnowledgeUpload > has a folder picker that reads relative paths, and uploads a f |
| the managers' filter: only mine (owner=me) | 1：KnowledgeAdmin > works on the base the manager picks: documents filtered by type |
| the managers' page keeps this base's documents | 1：KnowledgeAdmin > filters what it is given as well as asking for it, and shows on |
| the managers' page applies the state filter itself | 1：KnowledgeAdmin > filters what it is given as well as asking for it, and shows on |
| a zip into the member's own base names it "me" | 1：KnowledgeUpload > sends a zip to the import job and lists its entries until the  |
| a uri is visible ASCII: segments are percent-encoded | 2：uploadFiles (a folder, a few files) > creates the waiting version with the path ；uploadFiles (a folder, a few files) > writes a uri that is visible ASCII, as idp |
| a uri is shown decoded and cleaned | 1：uploadFiles (a folder, a few files) > writes a uri that is visible ASCII, as idp |
| the folder picker is a directory picker | 1：KnowledgeUpload > has a folder picker that reads relative paths, and uploads a f |
| a form with errors uploads nothing | 1：KnowledgeUpload > sends the metadata the form holds, and does not upload anythin |
| the zip entry takes a zip only | 1：KnowledgeUpload > says what a refused zip is, and a file that is not a zip is no |
| a path inside a zip is shown cleaned | 1：KnowledgeUpload > sends a zip to the import job and lists its entries until the  |
| a copy in a zip is shown as "same as …" | 1：KnowledgeUpload > sends a zip to the import job and lists its entries until the  |
| the zip entry sends the metadata and prefix | 1：KnowledgeUpload > sends a zip to the import job and lists its entries until the  |
| the text of a place is text (rendered as markup) | 2：KnowledgeDocument > reads the place that is clicked and renders it as text, neve；the knowledge pages' code > does not make markup out of a string, run one as cod |
| the text of a place loses control and bidirectional characters | 1：KnowledgeDocument > reads the place that is clicked and renders it as text, neve |
| an outline label is cleaned | 1：KnowledgeDocument > reads the place that is clicked and renders it as text, neve |
| an alias is cleaned | 2：KnowledgeDocument > reads the place that is clicked and renders it as text, neve；KnowledgeDocument > shows the document, its outline and aliases as plain text, h |
| a citation's place opens the outline entry with that label | 1：KnowledgeDocument > opens at the place a citation named when the outline has it, |
| the report starts with the open place | 1：KnowledgeDocument > reports a mistake, with the place that is open when there is |
| a report needs a text | 1：KnowledgeDocument > reports a mistake, with the place that is open when there is |
| a report without a place is about the whole document | 1：KnowledgeDocument > reports a mistake, with the place that is open when there is |
| the original is downloaded through the workspace route as a file | 1：KnowledgeDocument > downloads the original through the workspace route |
| a report's text is cleaned | 1：ReportList > shows a report as text only, opens its document at its place, and r |
| "resolve" only where the member may | 1：ReportList > offers no resolve to a reader who cannot resolve |
| a report opens its document at its place | 2：ReportList > shows a report as text only, opens its document at its place, and r；the inbox > has a "知识库报错" section fed live from idp-cmi for the member, and keep |
| the reports are read again after a resolve | 1：the inbox > has a "知识库报错" section fed live from idp-cmi for the member, and keep |
| the inbox section only with a knowledge base | 2：the inbox > has no such section when the workspace has no knowledge base, and sa；the shell > offers neither when the workspace has no knowledge base configured,  |
| the inbox section asks for the member's own reports | 1：the inbox > has a "知识库报错" section fed live from idp-cmi for the member, and keep |
| a run item's knowledge sources get the actions | 1：the inbox > passes the citation actions to a run item's sources |
| the citation actions need a document id that is one | 1：knowledge sources in the citation list > has the actions only for a document id  |
| "open" carries the place | 3：knowledge sources in the citation list > gives each knowledge source "打开" at its；knowledge sources in the citation list > shows a place that is hostile as plain  |
| a report from a citation needs a text | 1：knowledge sources in the citation list > gives each knowledge source "打开" at its |
| a report from a citation starts with its place | 1：knowledge sources in the citation list > gives each knowledge source "打开" at its |
| a citation's place is cleaned | 2：RunSources > treats every string of a knowledge source as hostile text；knowledge sources in the citation list > shows a place that is hostile as plain  |
| the managers' page is offered to managers only | 1：the shell > offers "我的知识库" to a member and "知识库管理" only to a manager of some bas |
| nothing is asked of idp-cmi without a knowledge base | 1：the shell > offers neither when the workspace has no knowledge base configured,  |
| "我的知识库" only with a knowledge base | 1：the shell > offers neither when the workspace has no knowledge base configured,  |
| "my knowledge base" shows the member's own base only | 1：MyKnowledge > lists the member's own base with status, conversion progress and m |
| "my knowledge base" asks for the member's own base | 1：MyKnowledge > lists the member's own base with status, conversion progress and m |
| "重新处理" for failed and no_text only | 1：MyKnowledge > offers "重新处理" for failed and no_text conversions only |
| a uri in the list is cleaned | 1：MyKnowledge > lists the member's own base with status, conversion progress and m |
| a title in the list is cleaned | 1：MyKnowledge > lists the member's own base with status, conversion progress and m |
| revoke asks first | 1：MyKnowledge > revokes only after the member says yes, and then asks again |
| the managers' filter: review overdue | 1：KnowledgeAdmin > works on the base the manager picks: documents filtered by type |
| the managers' page lists the open reports of its base | 1：KnowledgeAdmin > uploads into the picked base, and lists its open reports to res |

**验证**：`make test`（Go，含 `-race`）；`apps/web`：`npm run typecheck`、`npm test`（vitest 195 个，比这一步之前多 56 个）、`vite build`。Go 的集成测试（要 PostgreSQL）没有跑：没有碰存储。没有跑真实浏览器（jsdom 里不能验证文件夹选择器、下载与样式）。

**平台验收要在浏览器里查的**（经壳面对的转发，不绕过；Chromium 冒烟）：一个有 CMI 的工作区里，成员登录后导航有"我的知识库"，不管理任何库的成员**没有**"知识库管理"（管理者与 CMI 管理员有）；"我的知识库"：选一个文件夹（带子目录、含中文名与一个 `.DS_Store`），每个文件一条结果、同时最多 3 个在传（看网络面板）、内容相同的那个显示"与 … 相同，只入一份"、`.DS_Store` 标跳过；传一个 zip，条目逐个出现直到"导入完成"；一个损坏的 PDF 显示转换失败并有"重新处理"；撤回一个文档；文档页：大纲、点一处读出文字（文字里的 `<` 与 `&` 是字面的）、"下载原件"得到文件而不是在页面里打开（响应头在网络面板里是 `attachment`、`nosniff`、`sandbox`）、别名、"报错"；一次用到知识工具的运行：来源列表的知识来源有"打开"（到文档页那一处）与"报错"（位置已填），报了之后，**那份文档的负责人**的收件箱里有"知识库报错"并能标为已处理、报错人自己看不到处理按钮；不在该部门的成员取不到部门库文档的原件（`/v1/knowledge/documents/{id}/original` 是 404，页面显示"找不到对象"）；一个超过 50 MiB 的文件在页面上就被拒，直接 `curl` 一个声明了 51 MiB 的 PUT 得 413 且 CMI 的日志里没有这次请求；控制台没有 CSP 违规。

**没有做的**
- 文档页没有地址、刷新回收件箱；文档页没有搜索与文内查找（`context/find`）。
- 管理页没有批量操作，没有"复核到期挡在包外"（约定明说不在这一期）。
- 没有在真实浏览器里看样式；颜色用壳的主题变量。

## 30. D36：管理页用 CMI 给的 `canManage`/`canWrite`；"打开"按结构化位置 `locator`；`duplicate` 状态与导入条目的错误（2026-12-02 决策人委托维护方决定，接 D35）

依据：CMI `kb5`（760afc7，契约 `idp.telos.cmi` 1.8.0）的成员路由 `GET /v1/knowledge/bases`；idp-host `loc`（a82fc3b，契约 `idp.telos.host` **1.14.0**，D101）给每个 `knowledgeSources` 条目加的可选 `locator`；`kb5-api.md` 里 CMI 一侧的补充说明与我方的补充说明。**决策人委托维护方决定**，下面是维护方的决定。契约 `idp.telos.workspace` 仍是 1.6.0（这一版还没发布，只做新增）。**没有新的迁移**：迁移 0008 的 `knowledge_sources jsonb` 本来就能装 `locator`（要装的只是 JSON，上限 1 MiB 那条检查在下面 D36-3 里照顾到了）。

| # | 决策 | 理由 |
|---|---|---|
| D36-1 | **管理页的库来自 CMI 的成员路由，Workspace 不再自己筛**：`GET /v1/knowledge/bases` 转 CMI 的 `GET /v1/knowledge/bases`（成员本人的令牌），`canManage`、`canWrite`、`status` 原样交给页面（显示名清理成纯文字；名字不合形状、状态不是 `active`/`archived` 的一项不收；标志不是布尔值就是 502，不猜）。以前的"按 `managers` 名单与角色筛、管理员全算"整个拿掉。壳在 `me.knowledge` 为真时取一次：**只有存在 `canManage` 的库才显示"知识库管理"**，页面的库选择只列 `canManage` 的库，**只有选中的库 `canWrite` 才给上传**（归档的库：看得到文档与报错，说"现在不能上传"）；个人库在列表里（`scope` 为 `subject`，`canManage` 恒假），只是不在管理页。契约 `KnowledgeBase` 多了 `status`、`canWrite`、`canManage` | 标志在 CMI 里用 SQL 按写的规则算，Workspace 再算一遍就是第二套规则，迟早不一致 |
| D36-2 | **Workspace 服务器自己并不拒绝非管理者的管理动作，只靠 CMI**：所有 `/v1/knowledge/…` 路由只要求 `ws-member`（管理员角色也过，与全站一样），没有"是不是这个库的管理者"的检查；上传、建版本、导入、重新处理、撤回、处理报错是否被接受都由 CMI 判定，它的 403/404 原样（经 `systemProblem`，不含地址）到页面。页面隐藏"知识库管理"与上传只是方便，不是防护。有一个用例专门证明：对六条会写的路由，CMI 回 403，页面收到 403 `FORBIDDEN`（`…IsRefusedByIdpCMIAndTheRefusalReachesThePage`）。Workspace 自己的管理员角色（`ws-admin`）也**不**等于知识库的管理权（测试：只有 `ws-admin` 而 CMI 说 `canManage` 全假的成员看不到"知识库管理"） | CMI 是判定者；Workspace 不装作是 |
| D36-3 | **契约 1.14.0 的 `locator` 读入、校验、保存**：钉住的 HOST 契约换成 1.14.0（`tests/contracts/idp.telos.host/1.14.0/`，与 idp-host `api/contracts`（a82fc3b）逐字节相同，已用 `cmp` 核对；1.13.0 的副本用 `git rm` 去掉）。`ParseKnowledgeSources` 读每个来源的 `locator`：必须是对象、只有契约里的六个字段、类型与界限同 HOST（最多 16 个标题，标题、工作表、表名 1 到 500 字节，页与幻灯片 1 到 2^30，范围形如 `A12:F40`）、至少一个字段、**字符串里没有 NUL**（jsonb 存不了）、写成 JSON **不超过 2048 字节**（一个事项最多存 100 个来源在一列里、列上限 1 MiB；契约允许的 16×500 字节远大于任何真实的位置，超过的不存）。**不合格的 `locator` 只是不存，来源留着**（页面退回 `where`）。字符串**原样保存、不清理**（清理过的标题不再等于 CMI 大纲里的那个，对不上），只当文本显示。存储层（`KnowledgeSource.Valid`）再检查一遍。钉住测试加了一个：Workspace 读的每个 `KnowledgeSource` 与 `SourceLocator` 字段都在 1.14.0 里，契约自己的示例（含 `locator`）经读入全部保留。契约 `KnowledgeSource` 多可选的 `locator`，新定义 `SourceLocator` | 不比 HOST 更严也不更松，只多一条对本列的保护 |
| D36-4 | **前端读 `locator` 的两条路一样**：对话页的实时事件与重建历史（`readEvidence`）、收件箱（后端存的）都用 `readLocator`（`locator.ts`，纯函数）：形状不对就没有这个字段，来源留着。`RunSources` 的 `knowledge.open(documentId, where?, locator?)`，有合格的 `locator` 才传第三个参数。壳把它记在文档页的状态里 | D34-2：一个坏的事件不能让页面崩溃 |
| D36-5 | **"打开"的三条路**：(a) 来源有 `locator`：文档页取大纲，找**与它相同**的一项（字段与取值相同、类型严格、标题路径顺序相同、键的顺序无关：`sameLocator`），找到就打开并读那一项自己的 `locator`；(b) 大纲里没有这一项：用这个 `locator` **直接**读（`POST …/read`），页面写"引用的位置：<清理过的位置描述>（大纲里没有这一项，已直接读取）"；读失败就说原因，大纲照常可用；(c) 老的运行没有 `locator`：与 D35-12 一样按 `where` 找 `label` 相同的一项，找不到才写"大纲里没有对应的一项"（这句话只用于没有 `locator` 的来源）。**"报错"仍带 `where`**；从文档页报错时位置默认是当前打开的那一处（标签，或直接读时的位置描述）。位置描述 `describeLocator` 把标题路径写成"A › B · 第 3 页"、"第 N 张幻灯片"、"工作表 S · A12:F40"、"表 T"，每个字符串去掉控制与双向字符、整行至多 300 字符。大纲里 `locator` 不合格的项不列（读不了）。CMI 的 `label`（`A › B · Page 3`、`Slide N`、`Sheet!Range`、`Table X`）不保证与 HOST 的 `where` 同写法，所以不再靠它对 | 一个结构化位置比两边各写一行字可靠 |
| D36-6 | **`duplicate` 状态**（别名占位的那一版，没有文本、没有原件）：列表显示"重复（只入一份）"，没有"重新处理"，文档页说明它是别名、不取大纲、没有下载；"撤回"之前问的是"删除别名“…”？这只是去掉这个重复的路径，原来的那份文档不受影响"，成功后说"已删除别名" | CMI：撤回它就是删除这个别名 |
| D36-7 | **导入条目的 `error`**（`<代码>: 说明` 或 `internal error`）显示成"失败：说明（代码）"、"失败：内部错误"，说明清理成纯文本（`importError`） | 成员读说明，代码留给报问题 |
| D36-8 | **取舍**：来源的 `locator` 超过 2048 字节时不存（退回 `where`）；"打开"不在文档页里高亮读出的那一处在原文里的位置（只显示那一处的文字）；直接读用的是同一个预算（6000 个 token），长章节可能只读到前面；管理页仍不显示"复核到期挡在包外"（约定不在这一期） | |

**写测试的顺序与红**：测试先于实现，先在当时的代码上跑出红。Go：`TestHostContractPin`、`TestHostContractPinKnowledgeLocator`（1.14.0 的副本还不存在）、`TestContractFieldsMatchGo`（`KnowledgeSource` 的字段对不上），`TestAKnowledgeSourceKeepsItsLocator…`、`TestALocatorThatIsNotOneIsLeftOut…`、`TestTheStoreRefusesALocator…`（读入与校验还没有），`TestKnowledgeCallsCarryTheMembersOwnToken`（假 CMI 换成成员路由后 404）、`TestKnowledgeBasesAreWhatIdpCMIShowsTheMemberWithItsOwnFlags`、`TestKnowledgeBasesWhenIdpCMIAnswersSomethingElse`；`…RefusedByIdpCMIAndTheRefusalReachesThePage` 一开始就是绿的（它记下的是 Workspace 本来就这样做）。前端 19 个红：`knowledge.test.ts` 里三个 `locators` 用例、`events.test.ts` 两个、`KnowledgeCitations.test.tsx` 的 locator 两个与三个"壳"用例（`canManage` 门控）、`KnowledgeDocument.test.tsx` 的四个 locator 用例与 duplicate、`MyKnowledge.test.tsx` 的两个管理页门控与 duplicate、`KnowledgeUpload.test.tsx` 的导入错误形状。**集成**（真实 PostgreSQL，一个容器、用完删掉）：`TestWorkspaceEndToEnd/run-sources` 里加了带 `locator` 的知识来源与一个 `locator` 不合格的来源，把读入拿掉时红（`the locators: …` 没有 `locator`），恢复后绿；存储层没有改（`locator` 随 JSON 进同一列）。

**拿掉一个控制、看测试失败**（每一项在实现里拿掉一次，跑相关测试，记下失败的测试，恢复；2026-12-02 自己跑过，Go 17 项、前端 24 项，共 41 项，最终每一项都至少被一个用例抓住）。**第一遍有 4 项没被抓住**：页与幻灯片的范围（读入与 `Valid` 各有一道，实验改成两道一起拿掉才算）、2048 字节（实验写法有编译错误，改了）、大纲里 `locator` 不合格的项不列（补了测试）、"大纲里没有对应的一项"只用于没有 `locator` 的来源（那一个条件与 `!direct` 重复，代码里删掉了，没有留着一个测不出来的条件）。

Go（`internal/api/knowledge_test.go`、`internal/workspace/sources_test.go`、`contract_test.go`、`internal/dispatch/host_contract_test.go`）

| 控制 | 抓住它的用例（失败数：前两个） |
|---|---|
| bases: the member route of idp-cmi, not the administrators' | 2：BasesAreWhatIdpCMIShowsTheMemberWithItsOwnFlags；CallsCarryTheMembersOwnToken |
| bases: canManage is idp-cmi's, the workspace adds no rule (a CMI administrator role) | 1：BasesAreWhatIdpCMIShowsTheMemberWithItsOwnFlags |
| bases: canWrite is its own flag | 1：BasesAreWhatIdpCMIShowsTheMemberWithItsOwnFlags |
| bases: an entry that is not a base name is left out | 1：BasesAreWhatIdpCMIShowsTheMemberWithItsOwnFlags |
| bases: an entry with a status that is not one is left out | 1：BasesAreWhatIdpCMIShowsTheMemberWithItsOwnFlags |
| bases: the display name is cleaned | 1：BasesAreWhatIdpCMIShowsTheMemberWithItsOwnFlags |
| bases: an answer of another shape is not guessed at | 1：BasesWhenIdpCMIAnswersSomethingElse |
| locator: it is read from the host event | 3：AKnowledgeSourceKeepsItsLocatorAsTheHostGaveIt；ALocatorThatIsNotOneIsLeftOutAndTheSourceStays |
| locator: a field the contract does not have makes it not a locator | 1：ALocatorThatIsNotOneIsLeftOutAndTheSourceStays |
| locator: page and slide are integers from 1 to 2^30 | 1：ParseKnowledge… LocatorThatIsNotOne… |
| locator: no NUL in a string (jsonb cannot hold it) | 2：ALocatorThatIsNotOneIsLeftOutAndTheSourceStays；TheStoreRefusesALocatorThatIsNotOne |
| locator: at most 2048 bytes | 1：ALocatorThatIsNotOneIsLeftOut… |
| locator: at most 16 headings | 2：ALocatorThatIsNotOneIsLeftOutAndTheSourceStays；ContractAndGoAgreeOnWhatARunSourceIs |
| locator: a range is like A12:F40 | 3：ALocatorThatIsNotOneIsLeftOutAndTheSourceStays；ContractAndGoAgreeOnWhatARunSourceIs |
| locator: at least one field | 3：ALocatorThatIsNotOneIsLeftOutAndTheSourceStays；ContractAndGoAgreeOnWhatARunSourceIs |
| locator: the store checks it again | 2：ContractAndGoAgreeOnWhatARunSourceIs；TheStoreRefusesALocatorThatIsNotOne |
| locator: a heading must be text of 1 to 500 bytes | 2：ALocatorThatIsNotOneIsLeftOutAndTheSourceStays；ContractAndGoAgreeOnWhatARunSourceIs |

前端（`apps/web/test/…`）

| 控制 | 抓住它的用例（失败数：前两个，名字缩略） |
|---|---|
| a locator is read only when it is one: no unknown field | 2：locators (D36) > reads a locator only when it is one, and keeps its strings；the locator of a knowledge source (idp.telos.host 1.14.0, D36) > leaves the |
| a locator: page and slide are integers | 1：the locator of a knowledge source (idp.telos.host 1.14.0, D36) > leaves the |
| a locator: a range is like A12:F40 | 2：locators (D36) > reads a locator only when it is one, and keeps its strings；the locator of a knowledge source (idp.telos.host 1.14.0, D36) > leaves the |
| a locator: at most 16 headings | 2：locators (D36) > reads a locator only when it is one, and keeps its strings；the locator of a knowledge source (idp.telos.host 1.14.0, D36) > leaves the |
| two locators are the same when the heading path has the same order | 1：locators (D36) > compares two locators by what they say, not by the order o |
| two locators are the same whatever the order of their keys | 2：KnowledgeDocument opened at a locator (D36) > finds a sheet or a slide the ；locators (D36) > compares two locators by what they say, not by the order o |
| two locators are the same only with the same fields | 1：locators (D36) > compares two locators by what they say, not by the order o |
| a place is described cleaned | 2：KnowledgeDocument opened at a locator (D36) > reads the locator itself when；locators (D36) > says a place in plain words, cleaned: control and bidirect |
| a place is described cut short | 1：locators (D36) > says a place in plain words, cleaned: control and bidirect |
| the live event and the history keep the locator | 2：the locator of a knowledge source (idp.telos.host 1.14.0, D36) > has none f；the locator of a knowledge source (idp.telos.host 1.14.0, D36) > keeps a lo |
| "打开" passes the locator only when it is one | 1：the locator of a citation (D36) > opens by `where` alone for a source of an |
| "打开" carries the locator | 3：the locator of a citation (D36) > hands the structured place to "打开" togeth；the locator of a citation (D36) > opens at the place the locator names even |
| the shell hands the locator to the document page | 1：the shell > opens a citation at its locator through the whole shell: the in |
| the document page opens the outline entry with the same locator | 2：KnowledgeDocument opened at a locator (D36) > finds a sheet or a slide the ；KnowledgeDocument opened at a locator (D36) > opens the outline entry whose |
| the document page reads the locator itself when the outline has none like it | 2：KnowledgeDocument opened at a locator (D36) > reads the locator itself when；KnowledgeDocument opened at a locator (D36) > tells a direct read that fail |
| an outline entry that has no locator is not an entry | 1：KnowledgeDocument opened at a locator > lists only the outline entries it c |
| a duplicate is said to be an alias placeholder | 1：KnowledgeDocument > says a duplicate is an alias placeholder: no original t |
| revoking a duplicate says it is the alias that goes | 1：a document of status duplicate (an alias placeholder) > is shown as an alia |
| the managers page works on the bases that can be managed | 2：KnowledgeAdmin > is told "no base to manage" when the member can manage non；KnowledgeAdmin > lists the bases the member can manage and no other, and of |
| an upload is offered only where the base can take one | 1：KnowledgeAdmin > lists the bases the member can manage and no other, and of |
| "知识库管理" only with a base the member can manage | 2：the shell > offers "我的知识库" to a member and "知识库管理" only to a manager of som；the shell > offers "知识库管理" for a base the member can manage and for no othe |
| an import entry "internal error" is told | 2：: message" or "internal error", as text 15ms；KnowledgeUpload > shows the error of an import entry as idp-cmi writes it,  |
| an import entry code and message are told apart | 2：: message" or "internal error", as text 15ms；KnowledgeUpload > shows the error of an import entry as idp-cmi writes it,  |
| an import entry message is cleaned | 2：: message" or "internal error", as text 15ms；KnowledgeUpload > shows the error of an import entry as idp-cmi writes it,  |

**验证**：`make test`；`apps/web`：`npm run typecheck`、`npm test`（vitest 218 个）、`vite build`；Go 集成测试（一个 PostgreSQL 容器，用完已删）。没有跑真实浏览器。

**平台验收要在浏览器里补查的**：一次用知识工具的运行（idp-host 1.14.0 以上，来源带 `locator`）：来源列表"打开"直接到大纲里对应的那一项，文字就是那一处；换一份已被重新转换、大纲里没有那一项的文档，"打开"仍读出那一处并说明是直接读取；一个 1.14.0 之前的运行（没有 `locator`）仍按 `where` 打开；一个只能读、不能管理的成员没有"知识库管理"，管理者有；归档的库在管理页里说"现在不能上传"；列表里的 `duplicate` 项显示为别名，撤回前问"删除别名"。

### 评审之后的修正（接 D35、D36；2026-12-02 决策人委托维护方决定）

一次独立的安全评审（评审的是 215ebae）没有发现安全缺陷，提出两条应改的与几条小的；决策人委托维护方决定，下面是维护方的决定。**这些改了 D35-3、D35-9 与 D35-12 里写的东西：以这里为准。**

| # | 决策 | 理由 |
|---|---|---|
| D36-9 | **文件夹上传同时至多 2 个**（以前 3 个）：CMI 对一个调用者同时只收 2 个原件上传，且与导入共用，第三个会得 429。`MAX_PARALLEL = 2`，页面上的说明也改了 | 与 CMI 的限额一致 |
| D36-10 | **429 重试**：写版本与存原件、以及开始一个导入，遇到 429 都再试，最多 3 次，两次之间等 0.5 秒、1.5 秒；只有 429 重试（其他失败不重试）；第 3 次还是 429，文件标失败，写"请求太频繁，请稍后再试"。写版本那一步成功过的，重试的只是存原件，**不会再写一个版本**。CMI 要给导入单独的闸门，那以后导入不再挡上传；两种情况的代码是同一份（导入也走重试） | 限额是短暂的，不该因此丢文件 |
| D36-11 | **失败后撤回写下的版本**：一个文件在版本写下之后失败（原件没存上，不论原因），页面立即 `DELETE` 那个版本（PDF/Office 是等原件的占位版本，Markdown/文本是有文字没原件的现行版本，都占配额）；撤回也失败时，结果里说"写下的版本没能撤回，请到列表里撤回它"。内容重复（`duplicateOf`）不是失败：它是别名，不撤回。版本都没写成的（例如 403）没有什么要撤回 | 与 CMI 导入器自己的清理一致 |
| D36-12 | **同一个文件，文件夹与 zip 给出同一个 uri**：路径先转成 NFC；每一段按 Go 的 `url.PathEscape` 逐字节转义（`A-Za-z0-9-_.~` 与 `$&+=:@` 不动，其余每个 UTF-8 字节写成大写的 `%XX`；空格是 `%20`；`( ) ! * '` 与 `[ ]` 也转义；`/ ; , ? # %` 当然转义）；**不再裁空白、不再去掉任何字符、不再丢掉 `.`、`..` 与空段**——以前的 `encodeURIComponent`、裁剪、去控制字符会让 `Q&A (v2).pdf` 在两条路上得到两个 uri，CMI 的去重就对不上。**含 C0/C1 控制字符、双向字符或其他格式字符（Cf）的名字、空段、`.`、`..`、开头的 `/`、空路径，一律拒绝**，该文件标"失败"并说原因（与 CMI 对 zip 条目名拒绝的相同）；`.DS_Store` 之类不是知识库的类型的文件仍标"跳过"。**共用的测试向量**：`tests/vectors/kb-uri-vectors.json`（42 条：`Q&A (v2).pdf`、空格、中文、`+`、`%`、`#`、`?`、`;`、`=`、`@`、`,`、NFD 输入、反斜杠、表情，以及 20 条被拒的名字），前端测试逐条断言；Go 测试 `TestKnowledgeURIVectorsAreWhatGoPathEscapeWrites` 用真正的 `url.PathEscape` 核对同一份向量（所以期望值就是 Go 的行为）；CMI 一侧可以把同一份文件放进它自己的测试 | 一个文件只该有一个 uri |
| D36-13 | **传输时限与 CMI 对齐**：原件的上传与下载 10 分钟（`KnowledgeFileTransfer`，以前 15 分钟）；zip 的上传 5 分钟（`KnowledgeImportTransfer`），CMI 给导入的更短的上限定下来之后再对齐 | 不比 CMI 等得更久 |
| D36-14 | **下载链接在点击之后才释放**：`URL.revokeObjectURL` 延迟 1 秒，免得有的浏览器把点击后立即失效的链接的下载取消 | |
| D36-15 | **读源码的安全检查**（`knowledgeSecurity.test.ts`）也看 `Sources.tsx`、`Inbox.tsx`、`App.tsx`：不能有从字符串造标记、执行代码、iframe/embed/object/script、`javascript:`、除 Api 客户端之外的请求（`fetch(`、`XMLHttpRequest`、`WebSocket`），也不能用字面地址造 `src` 与 `href` | 共用文件里加了知识库的代码，要受同样的约束 |
| D36-16 | **前端的 `KbBase` 就是后端发的**：一个测试把前端类型（`Required<KbBase>`）的属性与契约 `KnowledgeBase` 的属性逐个比对（只有 `source` 是可选的），契约里去掉一个属性它就红 | e0d4a6d 换到 CMI 的成员路由之后确认 |
| D36-17 | **来自 CMI 的两件新东西，按评审给出的形状先写**：(a) 别名状态 **`orphaned`**（别名对应的文档被撤回或替换，原因在文档的 `reason`）：列表（"我的知识库"与管理页）显示"别名已失效"，在"转换"一栏写原因（`withdrawn`→"它对应的文档已被撤回"、`replaced`→"……已被新版本替换"，别的原因当文字显示、先清理）并说"请重新上传"，撤回前问的是"删除别名"；文档页同样说明、不取大纲；(b) **导入状态分页**：`GET /v1/knowledge/imports/{id}?after=&limit=`，答案里的 `next` 是下一页的游标；页面把一次答案的所有页读完再给界面（最多 50 页，游标重复就停），没有游标就是一页。**字段名（`reason`、`next`）是照描述猜的**，CMI 的补充说明出来之后核对、需要就改 | 描述里只有 `?after=`、`limit` 与 `orphaned`、`reason` 这几个词 |

**写测试的顺序与红**：先写测试，在当时的代码上跑出红，20 个前端用例失败（`knowledge.test.ts`：并行数 2 的两个、共用向量一个、不裁剪、NFC、被拒的名字、六个 429/清理用例、分页一个；`KnowledgeUpload.test.tsx` 两个；`KnowledgeDocument.test.tsx` 两个：下载释放与 `orphaned`；`MyKnowledge.test.tsx` 两个 `orphaned`；`knowledgeApi.test.ts` 一个：分页参数），Go 的传输时限一个（编译不过，常量还没有）。向量文件另有 Go 测试，写完就绿（它核对的是向量对 Go 行为的正确性）。读源码检查的扩展与 `KbBase` 契约比对一开始就是绿的（那些文件本来就干净），靠下面的拿掉实验证明它们抓得住。

**拿掉一个控制、看测试失败**（2026-12-02 自己跑过，共 36 项：Go 2、前端 34，最终每一项都至少被一个用例抓住；其中三项读源码检查与 `KbBase` 契约比对是手工跑的，其余用脚本）。**第一遍有 1 项没被抓住**：存原件成功之后把"已写下的版本"清空，那一行是多余的（之后不会再有失败走到撤回），已从代码里删掉。

| 控制 | 抓住它的用例（失败数：第一个） |
|---|---|
| a file window is 10 minutes (idp-cmi's) | 1：TransferWindowsDoNotOutlastIdpCMIs |
| an import window is shorter than a file's | 1：TransferWindowsDoNotOutlastIdpCMIs |
| at most two uploads at a time | 2：runQueue > never runs more than two at once (idp-cmi takes two uploads of a caller at a time),  |
| a 429 is tried again | 3：KnowledgeUpload > tries a zip again when idp-cmi answers 429 (an import shares its gate with th |
| at most three tries | 2：uploadFiles against idp-cmi's limits (429, and a version left behind) > gives up after three 42 |
| the wait grows between tries | 2：uploadFiles against idp-cmi's limits (429, and a version left behind) > gives up after three 42 |
| only a 429 is tried again | 1：uploadFiles against idp-cmi's limits (429, and a version left behind) > does not retry what is  |
| a file that failed after its version was written has the version revoked | 3：uploadFiles against idp-cmi's limits (429, and a version left behind) > does not retry what is  |
| a version that could not be revoked is said | 1：uploadFiles against idp-cmi's limits (429, and a version left behind) > revokes the active text |
| writing the version is tried again after a 429 | 1：uploadFiles against idp-cmi's limits (429, and a version left behind) > retries the writing of  |
| the original is tried again after a 429 | 2：uploadFiles against idp-cmi's limits (429, and a version left behind) > gives up after three 42 |
| the start of an import is tried again after a 429 | 2：KnowledgeUpload > tries a zip again when idp-cmi answers 429 (an import shares its gate with th |
| the zip form uses that retry | 1：KnowledgeUpload > tries a zip again when idp-cmi answers 429 (an import shares its gate with th |
| a name with an empty segment is refused | 1：uploadFiles (a folder, a few files) > writes the uri of every shared vector exactly as Go's url |
| a name with . or .. is refused | 2：uploadFiles (a folder, a few files) > refuses a file whose name idp-cmi would refuse, with a re |
| a name with a control, bidirectional or format character is refused | 2：KnowledgeUpload > has a folder picker that reads relative paths, and uploads a folder with a re |
| a refused name creates nothing | 2：KnowledgeUpload > has a folder picker that reads relative paths, and uploads a folder with a re |
| a uri is of the NFC form | 1：uploadFiles (a folder, a few files) > writes the uri of every shared vector exactly as Go's url |
| a uri keeps $ & + = : @ and nothing else of the reserved | 2：uploadFiles (a folder, a few files) > keeps what a trim or a strip would have changed: Q&A (v2) |
| a uri escapes in upper case | 2：uploadFiles (a folder, a few files) > creates the waiting version with the path in its uri and  |
| a uri escapes ( ) ! * and the quote like Go | 2：uploadFiles (a folder, a few files) > keeps what a trim or a strip would have changed: Q&A (v2) |
| a name is not trimmed | 1：uploadFiles (a folder, a few files) > keeps what a trim or a strip would have changed: Q&A (v2) |
| the pages of an import are read | 1：pollImport with a paged status > reads every page of the entries of one answer, by the cursor i |
| the pages of an import are not followed for ever | 1：pollImport with a paged status > does not follow a cursor for ever |
| a cursor used twice ends the reading | 1：pollImport with a paged status > stops when the cursor it is given is one it has already used |
| a page is asked for by its cursor | 1：the knowledge client > asks for a page of an import's entries by the cursor and the limit it is |
| an orphaned alias has its label | 3：KnowledgeDocument > says an orphaned alias no longer holds, with the reason, and asks to upload |
| an orphaned alias says what happened | 1：a document of status orphaned (an alias whose document is gone) > is shown in "my knowledge bas |
| an orphaned alias's reason is cleaned | 1：a document of status orphaned (an alias whose document is gone) > is shown in "my knowledge bas |
| an orphaned alias is removed as an alias | 1：KnowledgeDocument > says an orphaned alias no longer holds, with the reason, and asks to upload |
| the document page says an alias is orphaned | 1：KnowledgeDocument > says an orphaned alias no longer holds, with the reason, and asks to upload |
| the download link is revoked after the click | 1：KnowledgeDocument > downloads the original through the workspace route, and never offers to sho |
| the citation list is scanned: markup from a string | 1：knowledgeSecurity > the citation list, the inbox and the shell make no markup… |
| the inbox is scanned: a frame | 1：knowledgeSecurity > the citation list, the inbox and the shell make no markup… |
| the shell is scanned: a script | 1：knowledgeSecurity > the citation list, the inbox and the shell make no markup… |
| the front-end KnowledgeBase type is the contract's (a property removed from the schema) | 1：the base the page reads is the base the workspace sends |

**验证**：`make test`；`apps/web`：`npm run typecheck`、`npm test`（vitest 238 个）、`vite build`。没有碰存储，没有再跑集成测试。没有跑真实浏览器。

### 与 CMI 的最后对齐（接 D36-9 到 D36-17；2026-12-02 决策人委托维护方决定）

CMI 的评审补充说明（kb5-api.md 末尾）出来之后，维护方决定如下。**D36-12 里"反斜杠是字符"的向量作废，D36-17 里 `reason` 的位置与 D35-9 里 Markdown 与文本"不写 `awaitsOriginal`"改为下面的。**

| # | 决策 | 理由 |
|---|---|---|
| D36-18 | **文件名里有反斜杠也拒绝**（逐个上传时，该文件标"失败"并说原因：Windows 上打的压缩包拿它当路径分隔符）；同时把行分隔符 U+2028 与段分隔符 U+2029 也列入拒绝（CMI 本来就拒）。共用向量 `tests/vectors/kb-uri-vectors.json` 更新为 44 条：反斜杠那条移到"被拒"一组，另加 U+2028、U+2029 两条被拒的；其余不变。请 CMI 逐字节重新复制 | 与 CMI 对 zip 条目的规则一致，同一个文件的两条路只在"拒不拒"上不再有差别 |
| D36-19 | **导入请求必须带长度**：Workspace 把成员请求的 `Content-Length` 原样带给 CMI（不分块），没有长度的导入请求自己回 411 `LENGTH_REQUIRED`，不问 CMI。原件的上传仍可不带长度 | CMI 按 `Content-Length` 精确预留缓冲，分块的体它要预留两倍 |
| D36-20 | **Markdown 与纯文本也发 `awaitsOriginal: true`**（加 `text`），随后 `PUT …/original`：这样原件才是让版本生效、或发现它是副本的那一步，与 zip 的条目一致（CMI 那一侧正在加这个形状，说明出来之前按描述写）。文件按 UTF-8 **逐字节**读成文字：字节顺序标记与换行原样保留，**不是有效 UTF-8 的文件在页面上就拒**（说"请先转成 UTF-8"），不发出去。`PUT` 回 422（字节与文字不符）时，该文件标失败并说"写进去的文字与文件的字节对不上……请确认文件是 UTF-8 文本"，写下的版本照 D36-11 撤回。PDF 的 422 不用这句话 | 原件必须等于文字，CMI 才接受 |
| D36-21 | **名字确认**：分页 `?after=`、`limit`（缺省 100、至多 1000）、`next`；失效别名的原因在 **`duplicateOf.reason`**（不再读顶层的 `reason`），`withdrawn`、`expired`、`erased`、`failed`、`replaced` 五种各有说明（"已被撤回"、"已过期"、"已被擦除"、"转换失败，已不在"、"已被新版本替换"）；导入上传 5 分钟 | |
| D36-22 | **两个新的 429 分开说**：`IMPORT_LIMIT`（每人同时 3 个导入、租户 10 个、排队的压缩包合计 1 GiB）写明数字并说"等一个导入结束再传"，**不自动重试**（它是进行中的导入的数目，等一下不会好；重试只给上传并发的 `RATE_LIMITED`）；报错的 `RATE_LIMITED`（每人每小时 20 次）在文档页与引用列表的报错表单里说"报错太频繁：每小时最多 20 次"，已写的字保留 | |

**写测试的顺序与红**：向量文件先改，其余测试先写，在当时的代码上跑出红：Go 一个（没有长度的导入得 202 而不是 411）；前端 12 个——共用向量一个（反斜杠、U+2028/2029）、Markdown 与文本三个（BOM 与换行原样、非 UTF-8 拒绝、422 的说明）、原有的 Markdown 用例一个（现在要 `awaitsOriginal`）、`IMPORT_LIMIT` 不重试与说明三个（含组件）、报错限流三个、失效别名一个。"导入请求带长度、不分块"在 Go 里本来就是绿的（Go 的客户端设了 `ContentLength` 就不会分块），测试把它钉住。

**拿掉一个控制、看测试失败**（2026-12-02 自己跑过，16 项：Go 1、前端 15，最终每一项都被抓住；第一次前端那批因为我的脚本里一个模式写错（`\u2028` 被替换成了真的字符）整批没跑，改正后重跑）：没有长度的导入回 411；反斜杠与行、段分隔符被拒；Markdown 与文本也等原件；非 UTF-8 被拒；字节顺序标记保留；422 的说明；`IMPORT_LIMIT` 不重试；`IMPORT_LIMIT` 的说明；报错限流的说明；文档页与引用列表的报错都用这句；失效别名的原因读 `duplicateOf.reason`；`expired`、`erased`、`failed` 各自的说明。

**验证**：`make test`；`apps/web`：`npm run typecheck`、`npm test`（vitest 248 个）、`vite build`。

### 还有三种 CMI 拒绝、Workspace 以前放过的路径（接 D36-18；2026-12-02 决策人委托维护方决定）

| # | 决策 | 理由 |
|---|---|---|
| D36-23 | **再拒绝三种路径**，该文件标"失败"并说原因：(1) **以盘符开头**（第一段是 `字母:` 开头，如 `C:/a.pdf`、`c:x`；中间的段里出现不算）；(2) **按 UTF-8 超过 1024 个字节**（整条路径，按字节不按字符：341 个汉字加一个字母正好 1024，可以；342 个汉字 1026，不行）；(3) **孤立的 UTF-16 代理项**（半个字符，JSON 里写成 `\ud800`），**在任何编码之前就在原字符串上查**，因为一编码它就成了 U+FFFD，两个不同的名字会变成同一个。代理对（表情）是一个普通字符。共用向量更新为 **55 条**（新增：三种盘符、1025 与 1026 字节被拒、正好 1024 字节两种被接受、孤立的高位与低位代理项、结尾的高位代理项、一个代理对被接受；原来那条 `a:b$c.pdf` 以字母加冒号开头，按新规则要拒，改成 `ab:c$d.pdf`）。请 CMI 逐字节重新复制 | 与 CMI 对 zip 条目名拒绝的相同 |

**红与拿掉实验**：先改向量并写文字说明的测试，在当时的代码上红（共用向量一个；说明的用例一个）；之后绿。拿掉实验五项（盘符、长度、孤立代理项、代理项必须在原字符串上查、上限是 1024 不是 1023），每一项都被两个用例抓住（共用向量与说明）。**验证**：`make test`；`apps/web`：`npm run typecheck`、`npm test`（vitest 249 个）、`vite build`。

### zip 的上限改成 128 MiB（接 D35-3；2026-12-02 决策人委托维护方决定）

| # | 决策 | 理由 |
|---|---|---|
| D36-24 | **zip 压缩包上限 128 MiB**（以前 256 MiB，D35-3 里的数字以此为准）：页面在上传前就查（超过的不发，说"超过 128 MiB，没有上传：请拆成几个 zip 再传，或者直接上传文件夹"），Workspace 的路由对声明了长度的超限请求在问 CMI 之前回 413 `TOO_LARGE`（"the zip is larger than 128 MiB: split it into several zips, or upload the folder instead"），没声明长度的导入本来就是 411（D36-19）。**正好 128 MiB 接受，多一个字节拒绝**。展开后总大小的上限仍是 1 GiB（CMI 管）。原件的 50 MiB 不变 | 按默认预算，一个租户送不了比这更多的 zip（CMI 同时降到 128 MiB） |

**红与拿掉实验**：先写测试并在 256 MiB 的代码上跑出红（Go：多一个字节的 zip 得 202；前端：页面没有 zip 的大小检查）。拿掉实验五项（Go 的上限改成 129 MiB、Go 的拆分建议、页面的检查、页面把正好 128 MiB 也拒、页面的拆分建议），每一项都被抓住。**验证**：`make test`；`apps/web`：`npm run typecheck`、`npm test`（vitest 250 个）、`vite build`。

### 导入状态的翻页真的翻页（接 D36-17；2026-12-02 决策人委托维护方决定）

平台验收发现的错误：`GET /v1/knowledge/imports/{id}` 转给 CMI 时**没有带查询串**，`after` 与 `limit` 从来没有送到 CMI，所以经 Workspace 看到的每一页都是 CMI 的头 100 条、`next` 永远是 100；超过 100 条的导入读不过第一页，页面的轮询一直在取同一页。下面是修正。

| # | 决策 | 理由 |
|---|---|---|
| D36-25 | **这条路由转发 `after` 与 `limit`，并先校验**：`after` 是 CMI 给的游标（`next`），一个非负整数（1 到 9 位十进制数字）；`limit` 是 1 到 1000 的整数，写法规范（不收 `+5`、`007`）。别的值回 422 `INVALID`，**不问 CMI**；一个解析不了的查询串（例如 `after=1;2`）也是 422，不被悄悄当作没有游标。别的参数（尤其是 `subject`）仍不转发；空的 `after` 等于没有 | 游标的形状是 CMI 的（`strconv.Atoi`，非负）；不合格的值不该走到 CMI |
| D36-26 | **页面读到 `next` 没有就停；游标重复就停并报错，不再循环**：`ImportPagingError`——给的游标就是刚用过的那个、或以前用过的，或读满 50 页还有 `next`，都是一个不翻页的后端：读取停止，页面显示"导入状态的翻页出错：服务器给的游标重复了（或页数太多）……请稍后到列表里看这个导入的结果"，**半截的答案不交给界面当作整个**，也**不当作一次失败的请求重试**（以前的守卫是游标重复时悄悄停下、把第一页当全部）。对一个永远回 `next=100` 的后端，最多读两次（第一页，和 `after=100` 的那一页）就停；正常的三页导入（100、100、50）每条恰好读一次 | 以前的守卫在后端不翻页时静默地少给条目 |

**红与拿掉实验**：先写测试并在当时的代码上跑出红。Go：`TestKnowledgeImportStatusForwardsTheCursorAndTheLimit`（`after=100` 得到的还是第一页）与 `…RefusesACursorOrALimitThatIsNotOne…`（`after=abc` 得 200）；假 CMI 现在按位置分页（250 条，缺省 100，`next` 是下一页的位置），按它写的。前端 4 个：永远回同一个 `next`、游标永远新的（最多 50 页后报错）、翻页错误不当作请求失败重试、组件里的可见错误；正常三页的用例本来就绿（它钉住"每条恰好一次"）。拿掉实验 12 项（Go 6、前端 6）：转发 `after`、转发 `limit`、游标的形状、`limit` 的范围、`limit` 的规范写法（第一遍没被抓住，补了 `+5`、`007` 后抓住）、解析不了的查询串、游标重复即报错、50 页上限、各页相加、翻页错误不重试、请求里带游标、没有 `next` 就是最后一页，每一项都被抓住。**验证**：`make test`；`apps/web`：`npm run typecheck`、`npm test`（vitest 253 个）、`vite build`。

## 31. D37：删除会话与主体擦除（H6，2026-12-02 决策人委托维护方决定；设计在平台仓库 `docs/adr/h6-erasure-design.md` 第 7 节与第 3 节，配合 idp-host 分支 `h6` 的 `DELETE /v1/threads/{id}`、契约 idp.telos.workspace 1.7.0，迁移 0009）

设计审查（M7）对代码的判断逐条核对过，都成立：会话列表是 `action_invocations` 按 `result.threadId` 分组出来的（没有会话表）；`idp_ws_app` 对 `inbox_items`、`work_contexts`、`action_invocations`、`audit_events` 都没有 DELETE（对调用与审计连 UPDATE 也没有）；进程内的运行跟随者总是以 `put()` 结束，`PutItem` 是 upsert，会把删掉的事项再建出来；没有存下来的文件票据表，只有 `file_ticket_uses` 与 `file_runs_ended`；调用的参数只留摘要；浏览器把第一条提问当标题存在 `localStorage`，把会话 id 存在 `sessionStorage`。

| # | 决策 | 理由 |
|---|---|---|
| D37-1 | **删除会话是一行持久的任务**：表 `thread_deletions`，每个（租户、成员、会话）一行（唯一）；`DELETE /v1/workspaces/{ws}/conversations/{thread}` 只证明这是成员自己从这个工作空间发起的会话（用他自己的 `host.run` 调用，否则 404，别人的、别的租户的、不存在的都一样），写任务行，回 202；已有任务就回 200 与它现在的样子。任务做完行**不删**：它是会话的墓碑，之后对成员本人回 410，对别人仍是 404。后台工作线程（`internal/erase`）逐租户领任务（租约 2 分钟），失败按 2 秒起翻倍、最多 5 分钟重试，进度记在行里（`step`：0 没做，1 墓碑已写，2 idp-host 已删，3 本地已清；`state`：重试中或等会话；`attempts`），所以重启不丢 | 设计 7.1 |
| D37-2 | **顺序**：1) 给这个会话的每个运行写 Workspace 一侧的运行墓碑（表 `run_tombstones`，只有 id）；2) 用成员自己的令牌调 idp-host 的 DELETE；3) 清本地。`PutItem` 对 `run:<id>` 的事项**在自己的事务里**查墓碑（与会话的删除任务），有就回 `GONE`，跟随者不再把它写回去（跟随者对 `GONE` 不记警告）；检查与写入同一个咨询锁序（先会话、后运行）与任务共用，所以要么任务看得见这条事项并删掉它，要么跟随者看得见墓碑。跟随者带着会话 id（`runs.Run.Thread`）。第 3 步里会再收一遍这个会话的运行（第 1 步之后才记下的调用），再补墓碑、再删事项 | 跟随者必须输给墓碑 |
| D37-3 | **调 idp-host 用什么令牌（取舍，写明）**：用 **Workspace 平时替这位成员调 idp-host 的那一份**（令牌交换后发给 idp-host 的令牌，或不交换时成员自己的令牌），**在成员请求的那一刻取到**，用密钥封存后放进任务行（AES-GCM，密钥由主密钥 `IDP_WORKSPACE_ERASURE_KEY` 派生，绑定租户与用途，只存到第 2 步完成就清掉），同时放在进程内存里。**不存刷新令牌**（D25 本来就丢掉它），**不用服务凭据**（idp-host 的 DELETE 只认成员本人，服务凭据会越权）。令牌过期或会话结束：idp-host 回 401 或 403，任务停在 `awaiting_session`（丢掉那份令牌），页面说"等你重新登录后继续删除"；**成员下一次带令牌的请求**（会话列表、进度、再点删除）把当前请求的令牌交给任务（`Adopt`），任务马上继续。没有配主密钥时令牌只在内存里（重启后任务等成员的下一次请求）。后果：成员删完就永远不回来，idp-host 一侧要等账号停用后的主体擦除（idp-host 自己的域）才清；Workspace 一侧的列表、410 与墓碑已经生效，内容留到第 3 步，也就是成员回来或主体擦除 | 不留长期的成员凭据，又不让删除因为令牌过期而丢；会话结束后能继续 |
| D37-4 | **idp-host 回 404 或 410 也算做完**：同一个调用的 204 丢了、重试时会话已是墓碑，idp-host 回 404；会话也可能从未到过 idp-host。所有权已在建任务前用成员自己的调用记录证明过，所以"不在那里"就是"没有了"。401、403 是会话；429、5xx、网络错误一律重试 | 幂等 |
| D37-5 | **请求之后立刻生效的部分**：会话列表的查询排除有任务的会话（也排除任务之后才记下的调用）；对话相关的路由（消息、运行、事件、决定、取消）对成员本人回 410 `GONE`，对别人仍 404；`invoke` 对已删会话回 410（不去问 idp-host），对批准了擦除的主体回 409 `SUBJECT_ERASED`；会话列表的答案另给 `deletions`（没做完的任务），页面刷新后接着显示进度 | 浏览器里还留着旧 id 的页面要能说清楚 |
| D37-6 | **第 3 步清什么（一个事务，对象在提交前删，任何一步失败整个回滚、任务重试）**：这个会话的运行产生的、指派给成员的收件箱事项与标记；成员的、指的是这个会话（或这些事项）的工作上下文；交付给成员的文件（来源 `run:<id>`）与对象存储里的对象；这些运行的 `file_ticket_uses`；**调用行保留**，`result` 换成 `{"erased":true}`；运行写进 `file_runs_ended`（**不是**删它，没过期的票据继续无效）。成员自己上传的文件不属于会话，不动 | 设计 7.1；调用行是审计 |
| D37-7 | **主体擦除用统一接口**：`POST /api/v1/erasures {subject, reason}`、`POST …/{id}/approve`、`GET …/{id}`、`GET …/`；角色 `ws-eraser`（只有它，**管理员也不行**），`Idempotency-Key` 必带；新建 201、已有 200（同一主体，或同一人同一键的同一请求；同一键别的请求 409）；新建处于 `awaiting_approval`，另一位擦除员批准后才生效（同一位批准、请求人擦自己都是 409）；按（租户、主体）唯一，一行内容都没有也走到 `verified`，不回 404；别的租户 404。应答形状同 idp-cmi（`erasureId`、`status`、`domains`、`requestedBy`、`approvedBy`、`reasonSha256`、`attempts`、`createdAt`、`updatedAt`）。**主体只存租户密钥下的 HMAC**（租户密钥由主密钥派生，不另存），理由存摘要；主体本身封存到 `verified` 为止就清掉。记录永远保留 | 设计第 3 节 |
| D37-8 | **批准时与清理时做什么**：批准的事务里给此人的每个运行写墓碑（跟随者写不回去）；之后工作线程按域逐个事务清理、记行数，中断后接着做：`files`（成员文件与对象、他的运行的票据使用）、`inbox`（只指派给他的事项：标题换 `[erased]`、摘要、来源、知识来源、引用号、处理说明、事项动作、业务对象清空，指派换成标记；与别人共同指派的事项只把他换成标记）、`marks`、`contexts`（整行删：主键里就有他）、`connections`（未完成的连接）、`jobs`（他的删除任务）、`audit`（`member.put`、`member.remove` 的细节、资源与操作者换成标记）、`invocations`（`subject` 换成标记，`result` 与 `error.message`——包括 webhook 的应答体——换成墓碑，输入摘要、请求哈希、幂等键清掉，行保留）。标记是 `erased-` 加擦除 id 前八位，由擦除派生，不由主体派生。最后一域 `verify` 逐表把每一行当文本，找此人的 id；找到就失败、**全部域重来**。**工作空间成员资格不动**：那是账号停用（运行手册第 0 步），验证扫描也不含它 | 设计 7.2 |
| D37-9 | **专门的数据库角色 `idp_ws_eraser`**：删除任务与擦除都只走第二个连接池（`IDP_ERASER_DATABASE_URL`，`idp-workspace ensure-eraser-login`，口令 `IDP_ERASER_DB_PASSWORD`）。它只有：对任务、墓碑、擦除记录的读写；对调用只有读与**列授权**的更新（`subject`、`result`、`error`、摘要、幂等键、请求哈希）；对事项的删除与几列的更新；对标记、上下文、文件、票据使用、未完成连接的删除；对审计的读、插入与三列的更新。**没有**成员资格、应用、工作空间的任何权限。`idp_ws_app` 只多了对这三张新表的 SELECT：**没有加任何删除权限**。两个池互相拒绝对方的登录（应用池拒绝擦除登录，擦除池拒绝超级用户、BYPASSRLS、以及同时是应用角色成员的登录）。没配 `IDP_ERASER_DATABASE_URL` 时这些路由回 503 `NOT_CONFIGURED` | 设计 S1：不放宽应用角色 |
| D37-10 | **浏览器**：对话页多"删除会话"按钮，先用壳的 `confirm` 问一次；之后会话立刻出列、对话关闭，侧栏显示"正在删除会话…"，轮询进度直到 `done`，再提示"会话已删除"；`awaiting_session` 时说"等你重新登录后继续删除"；刷新页面后从会话列表里的 `deletions` 接着显示。**不再把提问写进 `localStorage`**：标题是服务端的——该会话在 idp-host 里的第一条用户消息（经 Workspace 的消息路由读），只在内存里，读不到时是"（无标题）"（智能体的选择仍存在 `localStorage`，那是应用与动作的名字，不是成员写的字）。删除的页面清掉 `sessionStorage` 里所有记着这个会话 id 的键（`idp.thread/…`，别的会话的不动）。仍拿着已删 id 的页面：打开、读历史得 410 就显示"这个会话已删除"并回到新对话；发送得 410 也一样，**提问留在输入框里**；发起页（Launcher）得 410 就忘掉那个会话、提示并让下一次发起开新对话；标题读取得 410 就悄悄把过时的条目从列表里拿掉 | 设计 7.1 浏览器存储 |
| D37-11 | **契约 1.7.0，只增不改**：`ConversationDeletion`、`Erasure`、`ErasureDomain`；会话列表的答案多 `deletions`；已删的会话与运行对本人回 410（以前该处是 404）。钉住的 idp.telos.host 仍是 1.14.0（HOST 1.15.0 的 DELETE 是调用，不是 Workspace 读的对象） | |
| D37-12 | **不在承诺范围、要写进 RUNBOOK 的**：备份、WAL 归档、时间点恢复与 VACUUM 之前的死元组；日志与追踪；一次已发出的 webhook 到应用后端的副本；成员删完不回来时 idp-host 一侧要等主体擦除（D37-3）；账号要先停用（第 0 步），主体擦除不动成员资格；管理员的配置动作与管理审计里的作者（设计第 9 节，保留期的取舍在平台一侧）。已知的极小窗口：一个在任务第 1 步之前开始、第 3 步之后才记下调用行的调用，其事项由会话级的检查拦住（`PutItem` 带会话 id），其调用行不会被洗（列表按任务排除它） | |

**平台要配置**：迁移 0009（owner 连接）；`idp-workspace ensure-eraser-login <登录名>` 与 `IDP_ERASER_DB_PASSWORD`；`IDP_ERASER_DATABASE_URL`（该登录，**不是** `idp_ws_svc`）；`IDP_WORKSPACE_ERASURE_KEY` 或 `_FILE`（至少 32 字节，轮换会使还没完成的删除任务里封存的令牌与未验证擦除里封存的主体打不开，所以要在没有未完成的任务时换，或接受任务回到 `awaiting_session`）；身份系统里给擦除员 `ws-eraser` 角色（至少两个人，且不是 `ws-admin` 才有的）；Workspace 的令牌里受众与角色声明不变；idp-host 一侧的 `IDP_ERASER_DATABASE_URL` 与它调 CMI 的 `cmi-host` 角色是 HOST 与 CMI 的事。

**红与拿掉实验**：前端测试（`apps/web/test/ConversationDeletion.test.tsx`，11 个）先写、在没有改任何前端代码时 10 个当时存在的全红（删除对话框、进度、等会话、刷新后接着显示、拒绝、sessionStorage、标题不进 localStorage、打开得 410、发送得 410、发起页得 410；"标题读不到就悄悄拿掉"是后来补的，没有单独看它在旧代码上红）。**后端：说实话，先写了实现、后写集成测试**（`tests/integration/h6_test.go`，9 个，真 PostgreSQL，假 idp-host 记录每次 DELETE 与令牌），所以后端的"红"是下面的拿掉实验：对每一道防线拿掉一处，对应的测试必须红。后端 36 行 + 前端 12 行，每一行都在拿掉后变红（有 4 行第一遍没有变红——运行墓碑的"结束"标记、令牌不入库（被成员轮询进度时的 `Adopt` 掩盖了，测试改成直接看表）、按键唯一索引、擦除池拒绝同时是应用成员的登录——补了测试后抓住）。后端：R1 PutItem 不查墓碑（跟随者建回事项）；R2 列表不排除；R3 第 1 步不写墓碑；R4 清理不删事项；R5 不删上下文；R6 不删交付的文件；R7 不删票据使用；R8 不写运行结束标记；R9 不洗调用结果；R10 对象删不掉被忽略；R11 令牌不入库；R12 idp-host 的 5xx 当成功；R13 等会话的任务不接新令牌；R14 已删 id 回 404；R15 已删会话还能继续；R16 不证明所有权；R17 管理员算擦除员；R18 请求人能批准；R19 自擦除；R20、R21 按主体、按键的唯一索引；R22 七个清理域各自什么也不做；R23 被擦除的主体还能发起；R24 应用角色多了 DELETE；R25 擦除角色能读成员资格；R26 应用池收擦除登录；R27 擦除池收应用登录；R28 擦除角色可改调用的任何列；R29 封存不绑租户；R30 HMAC 不按租户。前端：F1 不问；F2 不清 sessionStorage；F3 清掉所有会话键；F4、F5 标题又写进 localStorage；F6、F7 打开与发送的 410；F8 不轮询到完成；F9 刷新后不接着显示；F10 等会话说成普通进度；F11 发起页不忘掉；F12 过时条目不拿掉。

**验证**：`make test`；`apps/web`：`npm run typecheck`、`npm test`（vitest 264 个）、`vite build`；一个 PostgreSQL 容器上的 `go test ./tests/integration/`（含 9 个新的）。没有跑真实 idp-host、真实浏览器与对象存储（`TestFilesInTheObjectStore` 因没配 RustFS 而跳过，对象的删除用内存假对象存储测）。

### 评审之后的修正（接 D37；2026-12-02 决策人委托维护方决定）

独立评审没有发现必须改的错，指出四处应该改和六处小问题。**迁移 0009 还没推送，所以就地改了它**（没有加迁移 0010）。**D37-1、D37-3、D37-6 里步骤的编号与顺序以下面为准。**

| # | 决策 | 理由 |
|---|---|---|
| D37-13 | **别人的行里对此人的引用做假名化，不删，擦除能验证**：此人 id 在别人的结构化字段里原样出现（别人的工作上下文里的业务对象 `{employee: <id>}`、事项的 `entities`、`actions`、`ref`、`resolution`、调用的 `target`、审计的 `detail`）时，把这个 JSON 字符串换成擦除的标记（新域 `references`，SQL 函数 `erase_json_replace`），内容的其余部分保留。验证（`verify`）不再把整行当文本找，而是**从目录列出 public 模式下的每张表**（只排除有声明的：擦除记录、迁移记录、租户、工作空间成员资格与管理员的配置记录），逐列查此人 id：文本列相等、文本数组含有、JSON 列里含这个字符串（按 JSON 转义的写法）。**不覆盖的，在代码里写明（`VerifyNotCovered`）：别人内容里的自由文本提到此人（例如别人的事项标题里写了名字）。**读不了某张表是错误（说出表名），不是通过；新增的表自动被读 | 评审的复现：别人的上下文里有此人，擦除永远验证不了 |
| D37-14 | **擦除失败有终点**：失败最多试 5 次（与 CMI 一致，`MaxErasureAttempts`），之后停在 `failed`，`domains` 里写原因（表.列与行数，不含值），主体的封存留着，供运维处理；不再重试。每次失败后退避（默认 5 秒起翻倍，上限 5 分钟，可配）；验证失败时全部域重来 | 不能永远循环 |
| D37-15 | **删除任务的顺序改成：1 墓碑、2 本地清理、3 调 idp-host**（`step` 的 2 现在是"本地已清"，3 是"idp-host 已删，任务完成"）。本地清理不需要 idp-host，墓碑已经挡住跟随者，所以任务停在 `awaiting_session` 时 Workspace 里已经什么都看不到；成员没回来之前只剩 idp-host 一侧要等 | 评审的复现 |
| D37-16 | **只清只属于此人的事项**：只指派给此人**且没有任何角色**的事项才清内容；指派给此人加别的主体或角色的事项保留内容，只把此人从指派里换成标记 | 不过度清洗 |
| D37-17 | **对象在提交之后删**：清理事务里文件行删掉，并为每个对象写一行 `file_object_tombstones`；事务提交后才删对象，成功才删这行墓碑；删不掉的留着，下一轮（工作线程每轮先扫一遍）与擦除的验证之前再试；对象已不存在算成功。所以**不会有一行文件记录指向已经没有的对象**（那会 500）；删不掉的是没有行的对象，墓碑记着它 | |
| D37-18 | **擦除角色的授权收窄**：`erasures` 只给 SELECT、INSERT，和工作线程真正改的十列的 UPDATE（`status, domains, attempts, approved_by, approved_at, not_before, lease_until, updated_at, subject_sealed, verified_at`）；请求人、主体 HMAC、理由摘要、幂等键不能改。为 `references` 另给 `work_contexts(context, version, updated_at)`、调用的 `target`、事项的 `ref` 列的 UPDATE | 最小权限 |
| D37-19 | **封存的令牌**：附加数据绑定租户、用途、**任务 id 与主体**（移到别的行就打不开）；工作线程每轮清掉内存里已不在待办的任务的令牌（不管是谁做完的）；**静态服务凭据（`AuthStatic`）不封存、不放内存**，任务运行时直接用静态凭据；`CreateDeletion` 与 `AdoptToken` 自己封存，调用方只给令牌 | |
| D37-20 | **主体不能批准对自己的擦除**（批准人等于主体回 409，与 HOST 一致）；**清理删除所有指着被删运行的事项**，不论生产者、不论指派给谁（以前只删 `idp-workspace` 产的、指派给成员的） | |
| D37-21 | **浏览器启动时清掉旧版本留下的标题**：`localStorage` 里所有 `idp.conversation-title/` 开头的键（任何工作空间）在壳加载时（`main.tsx`）和对话页挂载时删除，别的键不动 | H6 之前的壳把每个会话的第一条提问存在这些键里 |

**红与拿掉实验（这一轮先写测试、先看它们红，后端也是）**：先写测试再改代码，红的有——后端：别人行里的引用让擦除永远验证不了（等不到 `verified`）；擦除不止境地重试（试了多于 5 次，或根本等不到 `failed`）；读不了的表被悄悄放过（新表 `zz_unreadable`）；整库扫描找不到新表里的泄漏（`zz_leak`）；任务停在等会话时事项还看得见；对象删不掉时文件行还在（以前保留行）、HOST 在本地清完之前就被调用；擦除角色能改 `requested_by` 等四列；一个任务封存的令牌搬到另一行还能用来删别人的会话；内存里的令牌不会被清；静态凭据被封存进行里；主体批准了对自己的擦除；别的生产者的事项没被清。前端：两个旧标题键的测试。（为了让测试能编译，红之前先加了两个无行为的脚手架：`Eraser.ErasureBackoff` 字段与 `Worker.Held()`。）旧测试里按旧顺序写的期望（步骤号、"本地清理不早于 idp-host"）一并改成新顺序。拿掉实验 S1 到 S14、W1，每一项都被抓住（S9、S9b 各拿掉一边时仍绿，因为另一边的失败已经让任务等会话；两边一起拿掉才抓住，记为 S9c；S11 第一版因为编译错误而红，改成能编译的 S11b 后抓住）：S1 `references` 域什么也不做；S2 失败的擦除无限重试；S3 读不了的表被跳过；S4 带角色的共享事项被清；S5 清理在 idp-host 之前被跳过；S6 不写对象墓碑；S7 删不掉的对象被遗忘；S8 擦除角色可改 `erasures` 的任何列；S9c 封存不绑任务与主体；S10 不清内存里的令牌；S11b 静态凭据入库；S12 主体批准自己的擦除；S13 只清跟随者产的事项；S14 表清单不是目录；W1 不清旧标题。

### 第三轮复核之后的修正（接 D37-13 到 D37-21；2026-12-02 决策人委托维护方决定）

复核确认前一轮的修正都成立，指出前一轮改动带出的两处问题和一处小问题。**迁移 0009 仍未推送，继续就地改**。**D37-13 的"整份文档里等于此人 id 的字符串都换"以下面的 D37-23 为准；D37-17 里"每一轮、每个任务都扫全部墓碑"以下面的 D37-22 为准。**

| # | 决策 | 理由 |
|---|---|---|
| D37-22 | **一个对象被存储永久拒绝，不拦住任何别人**：删除任务（`Clean`）与擦除（`files` 之后、验证之前）只冲自己的墓碑——墓碑表加了 `ref`（任务或擦除的 id），`FlushObjects(租户, ref)` 只删这个 ref 的对象，失败只算这一个任务或擦除的失败。租户范围的清扫（`SweepObjects`，工作线程每轮先做）是尽力而为：记日志，越过失败的键继续，**永远不让任何任务或擦除失败**；按 `tried_at` 最久的先试，一个永远删不掉的键饿不死别的。对象已不存在算成功 | 评审的复现：bob 的对象被对象锁挡住，carol 的删除卡在第 1 步，zed（没有文件）的擦除在 `files` 域失败 |
| D37-23 | **`references` 域只改"已知装着一个人"的字段**：指派列表；审计细节、调用 `target`、事项 `resolution` 里**主体键**（`subject, member, actor, by, requestedBy, approvedBy, owner, user`，代码里的 `PrincipalKeys`）的值；实体引用 `{type, id}` 里 **type 是人的类型**的（默认 `member, employee, user, person`，环境变量 `IDP_WORKSPACE_ERASURE_PERSON_TYPES` 用逗号分隔配置）。别的一概不动：一个编号 `1001` 既是员工号又可能是订单号，`{order, 1001}`、`ref.id`、生产者的 `actions`、webhook 正文里的 `1001` 都是别人的业务数据，擦除不改 | 评审的复现：主体 id 是 `1001` 时，别人的订单实体和 `ref.id` 被改坏 |
| D37-24 | **`verify` 只查这些字段，并声明查不到的**：整库从目录列出的文本列与文本数组列（此人自己的行：`subject`、`owner`、指派……）按**相等**查；JSON 只查上面那几处（审计细节、调用 `target`、事项 `resolution` 的主体键，事项与工作上下文里人类型的实体）。不再扫别人行里任意的 JSON，所以生产者的 `input` 里有个键恰好等于此人 id 不会让验证永远失败。**不覆盖的（代码里 `VerifyNotCovered`）**：别人内容里的自由文本提到此人；此人的 id 作为非人类型的实体、作为非主体键下的值、作为键、或在生产者或应用的载荷里的别处。读不了某张表仍是错误 | 评审的小问题随 D37-23 解决 |

**红与拿掉实验**：先写测试、看它们红，再改代码。红的：`TestH6ALockedObjectBlocksNobodyElse`（carol 的删除等不到完成）；`TestH6ReferencesNameOnlyPersons`（`{order, 1001}`、`ref.id`、审计里非主体键下的 `1001` 都被改成标记，人类型的该改而改了）；`TestH6PersonTypesAreConfigurable`（`badge` 没被当成人的类型）；`TestH6ProducerPayloadKeyDoesNotBlockVerification`（键等于主体 id，擦除到不了 `verified`）。（为了编译，先加了 `Eraser.PersonTypes` 字段与测试里的对象锁；清扫的测试后来补了一个没有人在等的墓碑，因为任务自己的重试会掩盖清扫。）拿掉实验 T1 到 T7 每一项都被抓住：T1 任务冲整个租户的键；T2 不清扫；T3 擦除冲整个租户的键；T4 任何类型的实体引用都改；T5 任何键下的值都改；T6 验证又去扫生产者载荷；T7 忽略配置的人类型。（T2 第一遍是绿的，补了孤立墓碑的断言后抓住。）

### 终态失败、只擦除令牌、保留的主体名（接 D37-24；2026-12-02 决策人委托维护方决定）

与 HOST、CMI、idp-mcp 一致。**迁移 0009 仍未推送，继续就地改**。**D37-14 里"停在 `failed`、不再重试"的说法，以及重试时用 `failed` 的做法，以下面为准。**

| # | 决策 | 理由 |
|---|---|---|
| D37-25 | **`failed` 就是终态**：还在重试的擦除是 `pending`，带 `attempts`、`not_before`，原因写在 `domains` 里；试满 5 次（`MaxErasureAttempts`）才是 `failed`，不再被工作线程领取。唯一索引改成 `(租户, 主体 HMAC) WHERE status <> 'failed'`：一个终态失败的擦除不再占着这个主体。之后对该主体的新请求**新建**一个擦除（201，仍要另一位批准），它自己封存主体、所有域重新做；新建时把旧的终态擦除里封存的主体清掉。重试中的擦除再被请求时仍原样返回（200）。工作线程里一个擦除出错只记日志，继续下一个擦除、下一个租户 | 运维修好原因之后要能再来一次；`failed` 不能既指"在重试"又指"完了" |
| D37-26 | **只持有 `ws-eraser` 的令牌只能走擦除路由**：认证之后、进路由之前统一检查，主体的角色全是 `ws-eraser` 时，除 `/api/v1/erasures…` 以外的所有路径回 403（包括 `GET /v1/me`，以前只要认证就给）。新加的路由即使忘了写角色检查也是关着的。测试走路由器真实登记的全部路由（`API.Routes()`） | 评审在 idp-mcp 里发现擦除员令牌能读调用审计 |
| D37-27 | **不能作为擦除主体的名字回 422**：空（或只有空白）、`(none)`、以 `erased-` 或 `deleted-` 开头（那是删除与擦除自己写在名字位置上的标记）、含控制字符、超过 512 个字符（以前是 256 个字节） | 防止误擦标记或占位符 |

**红与拿掉实验**：先写测试、先看红。红的：`TestH6FailedIsTerminalAndANewRequestTakesOver`（重试中的擦除是 `failed`；终态失败后新请求回的是死的旧擦除）、`TestH6EraserOnlyTokenIsRefusedOnEveryOtherRoute`（`GET /v1/me` 回 200）、`TestH6ReservedSubjectsAreRefused`（`(none)`、`erased-…`、`deleted-…`、三种控制字符的名字都被收下并建了擦除）。`TestH6OneFailingErasureDoesNotBlockAnotherTenant` 写出来就是绿的（行为本来就对），是守卫。拿掉实验：U1 失败的擦除仍占着主体；U2 重试中也叫 `failed`；U3 新擦除不清旧的封存主体；U4 去掉擦除员令牌的统一拒绝；U5 保留名被收下；U6 控制字符被收下；U7 没有长度限制——全部被抓住。U8 工作线程在第一个出错的擦除后就停：**没有被抓住**，因为那只让同一轮里排在后面的租户晚一轮（40 毫秒）才被处理，行为上分不出来，守卫测试仍保留。

### 擦除员令牌的判定、接管的时机、主体名的规则（接 D37-25 到 D37-27；2026-12-02 决策人委托维护方决定）

| # | 决策 | 理由 |
|---|---|---|
| D37-28 | **擦除员令牌的判定看 Workspace 认识的角色**：令牌持有 `ws-eraser`，而且没有 Workspace 授予过权限的别的角色（`ws-admin`、`ws-member`、`ws-producer`），就只能走擦除路由；身份系统默认塞进令牌的角色（`offline_access`、`default-roles-…`）Workspace 不认识，不算。以前要求**全部**角色都是 `ws-eraser`，真实令牌带着默认角色时守卫就不生效。擦除路径是精确的 `/api/v1/erasures`，或 `/api/v1/erasures/` 之下；`/api/v1/erasuresX` 不是 | 评审 |
| D37-29 | **接管在批准时，不在请求时**：新擦除被**批准**时，才把同一主体的、终态失败的旧擦除里封存的主体清掉（D37-25 写的是新建时）。请求了没人批准，运维不会丢掉旧的那条 | 评审 |
| D37-30 | **主体名的规则（四个组件一样）**：422 当且仅当——去掉 Unicode 空白后为空；恰好是 `(none)` 或 `[erased]`；以 `erased-` 或 `deleted-` 开头（不分大小写）；不是有效的 UTF-8；含任何控制字符（C0、DEL、C1，`unicode.IsControl`）；超过 512 个字符。共用向量写在 `adapters/store/postgres/subject_test.go`：拒绝 `""`、`"  "`、`(none)`、`[erased]`、`erased-1`、`Erased-1`、`DELETED-x`、`a\x00b`、`a\nb`、`a\u0085b`、`a\x7fb`、`\xff`、513 个 `é`；接受 512 个 `é`、`erased`、`alice-erased-1`、`ops`、UUID | 评审 |

**红与拿掉实验**：先写测试看红：`TestH6EraserGuardIgnoresRolesTheWorkspaceDoesNotKnow`（带 `offline_access`、`default-roles-idp` 的擦除员令牌 `GET /v1/me` 回 200；`/api/v1/erasuresX` 过了守卫）；`TestH6FailedIsTerminalAndANewRequestTakesOver` 改成"请求后旧的封存仍在、批准后才清"（请求时就被清了）；`TestValidSubjectVectors`（`[erased]`、`Erased-1`、`DELETED-x`、`\xff` 被收下）。拿掉实验 V1 到 V9：V1 守卫要求全部角色都是 `ws-eraser`；V2 守卫对任何有 `ws-eraser` 的令牌生效（成员兼擦除员也被拦）；V3 路径是裸前缀；V4 请求时接管；V5 不接管；V6 收 `[erased]`；V7 前缀区分大小写；V8 收无效 UTF-8；V9 收 C1 控制字符——全部被抓住。

## 32. D38：活动（ACTIVITY_SNAPSHOT）先忽略，历史跳过活动消息（2026-12-03 决策人委托维护方决定；配合 idp-host 分支 `so`、契约 idp.telos.host 1.16.0，设计 `host-structured-output-design.md` 第 9 节，A17；活动的渲染是 D31，以后）

| # | 决策 | 理由 |
|---|---|---|
| D38-1 | **事件流里的 `ACTIVITY_SNAPSHOT` 当作不认识的事件**：对话状态除 `lastEventId` 外不变，这条前后的事件照常生效；活动交付的运行没有任何 `TEXT_MESSAGE_*`，流是 `RUN_STARTED … ACTIVITY_SNAPSHOT … RUN_FINISHED`，运行照常结束。收件箱的跟随者（Go）同样忽略它：运行结束、没有文字，事项的摘要是原来的"没有文字回答"，活动的内容不进事项 | 活动现在不渲染（D31） |
| D38-2 | **历史跳过 `kind: "activity"` 的消息**（`GET /v1/threads/{id}/messages` 现在可能带 `{id: "act_<run>", role: "assistant", kind: "activity", activityType, content: "<JSON 文本>"}`），不再把那段 JSON 当成助手的气泡；`HostMessage` 多了可选的 `kind`、`activityType`。Workspace **不把历史或消息发回 HOST**（发给 HOST 的只有成员这一句提问），所以不存在加上 `kind` 或 `activityType` 的地方 | 避免原始 JSON 出现在页面上 |
| D38-3 | **已完成而没有文字的运行显示一行淡色的"已完成（没有文字回答）"**，不再留一个空的助手气泡（以前页脚也没有内容，整块是空的）。条件是：运行已完成、没有任何块、没有来源。我没有写成"已生成界面结果"，因为事件被忽略后页面并不知道这次运行是活动交付（对话状态在这个事件上不能变）；一个失败的、等待中的运行不受影响。D31 渲染活动时会替换这一行 | 看得出运行结束了，又不说错 |
| D38-4 | **别处检查过**：会话标题取第一条 `role: user` 的消息（不会是活动）；"我的记忆"导出是 CMI 的记忆，不涉及消息；收件箱事项由跟随者按文字事件写（见 D38-1）；Go 一侧中继消息是原样转交。**契约钉住的版本不升**，仍是 1.14.0：钉住的副本必须与登记的那份逐字节相同，1.16.0 还没有登记到本仓库能看到的地方；Workspace 读的 AgentRun 字段（`runId`、`threadId`、`status`）在 1.16.0 里没有变，是只增不改，等登记之后再升 | |

**红与拿掉实验**：先写测试看红：历史里的活动消息显示成了原始 JSON 的气泡（2 个）；已完成而没有文字的运行（历史里与实时）没有那一行（2 个）。"事件被忽略"的两个（reducer）与 Go 跟随者的一个写出来就是绿的（本来就忽略未知事件），是钉住行为的守卫。拿掉实验：A1 历史不再跳过活动消息；A2 去掉那一行；A3 reducer 把活动渲染成块（守卫红）——全部被抓住。**验证**：`apps/web`：`npm run typecheck`、`npm test`（272）、`vite build`；`make test`。

## 33. D39：交付与删除的竞态、文件名里的双向与格式字符（2026-12-03 决策人委托维护方决定；设计 `delegated-delivery-and-export-design.md` 第 6.6 节，审查 M3、S8）

| # | 决策 | 理由 |
|---|---|---|
| D39-1 | **`PutFile` 在自己的事务里取运行锁，再查运行是否还在**：来源是 `run:<id>` 时，先取 `lockRun`（删除任务写墓碑与清理取的是同一把），再查 `run_tombstones`（有就回 `GONE`，410）与 `file_runs_ended`（有就回 `TICKET_ENDED`），任一成立就什么都不存：对象还没放，行也没写，所以不留孤儿文件，也不留孤儿对象。内部文件端点在 `SpendTicket` 之后才读正文（至多 25 MB），在那段时间里提交的删除，以前会留下一个来源是 `run:<根运行>` 的文件，列表里一直看得到；现在这个交付被拒绝。锁的顺序与删除一致（删除先会话锁、后运行锁；交付只取运行锁，不会成环）。上传（来源 `upload`）不受影响。根运行本来就有这个竞态，一起修了 | 设计 6.6；审查 M3 |
| D39-2 | **`SafeName` 去掉双向控制与格式字符**：U+202A–202E、U+2066–2069、U+200B–200F、U+FEFF，另加 U+2060（词连接符）与 U+061C（阿拉伯字母标记）。`invoice<U+202E>fdp.exe` 现在是 `invoicefdp.exe`，扩展名就是 `.exe`，不会显示成 `.pdf` 之类；整个名字只剩这类字符时没有名字（空） | 审查 S8 |
| D39-3 | **强制扩展名的函数 `files.WithExtension(name, ext)`**：先过 `SafeName`，去掉原来的扩展名，再加上新的（小写，带不带点都行），所以文件被检查和提供所用的扩展名就是名字最后的那个；超过 200 字节时截词干、保留扩展名；没有名字时返回空。Workspace 现在没有哪处强制扩展名，这是给导出等以后要强制的地方用的 | 设计 6.6 |

**红与拿掉实验**：先写测试看红：`TestSafeNameDropsBidiAndFormatCharacters`、`TestWithExtensionReplacesTheOldOne`（先加了不改名字的占位函数，让测试能编译）、`TestH6DeliveryAfterTheRunWasDeletedStoresNothing`（SpendTicket 之后删除提交，再 `PutFile`：交付被收下，留下孤儿文件）、`TestH6DeliveryAfterTheRunEndedOrWasTombstonedIsRefused`（已结束的运行仍收交付）。竞态按先后次序确定地复现，没有靠计时。拿掉实验 X1 到 X7 全部被抓住：X1 交付既不取锁也不复查；X2 墓碑的检查去掉；X3 结束标记的检查去掉；X4 `SafeName` 不去格式字符；X5 少了 U+2066–2069；X6 零宽字符的范围缩短；X7 强制扩展名时不去掉旧的。**没有测试能抓住"不取运行锁"本身**（只有两个事务真交错时才有差别，先后次序的测试看不到）；它由复查（X1）保证结果，锁保证复查与删除不交错。已有的几个集成测试在运行结束之后才存文件，改成先取下结束标记（真实的交付发生在运行进行中）。

### 接 D39：所有格式字符、运行锁在上传期间持有（2026-12-03 决策人委托维护方决定）

| # | 决策 | 理由 |
|---|---|---|
| D39-4 | **`SafeName` 与 `WithExtension` 去掉所有 Unicode 格式字符（类别 `Cf`），不再用固定的清单**：除了 D39-2 列的，还包括不可见运算符 U+2061–2064、U+206A–206F、行间注解 U+FFF9–FFFB、软连字符 U+00AD、蒙古文元音分隔符 U+180E、语言标签字符（U+E0001、U+E0020–E007F）。判断就是 `unicode.Is(unicode.Cf, r)`，以后 Unicode 增加的格式字符自动跟上 | 审查：固定清单漏了这些 |
| D39-5 | **记录，没有改代码：运行锁在对象存储的 `Put` 期间一直持有**。`PutFile` 在同一个事务里先取运行锁、再把对象放进对象存储、再写行，所以一次正在进行的上传（至多 25 MB）会让同一个运行的删除等到上传完。**接受**：另一种做法（先放对象、事务外检查）在被拒绝时会留下要清理的对象，而现在拒绝时什么也不会留下。等待只发生在同一个运行的交付与删除之间 | 审查 |

**红与拿掉实验**：先写测试看红：`TestSafeNameDropsBidiAndFormatCharacters` 加了六组（不可见运算符、U+206A–206F、行间注解、软连字符、U+180E、标签字符），`TestWithExtensionReplacesTheOldOne` 加了两组，固定清单下六组红。拿掉实验 X8：`displayControl` 换回固定清单，测试红。

## 34. D40：成员附的 PNG、JPEG 交给能看图的模型——查看票据（2026-12-09 决策人委托维护方决定；设计在平台仓库 `docs/adr/image-input-design.md` 第 2.4、5、12 节与第 13、14 节，配合 idp-host 契约 idp.telos.host 1.17.0）

| # | 决策 | 理由 |
|---|---|---|
| D40-1 | **第三种票据 `kind: view`（`Ticketer.View`）**：声明同读票据（`tenant_id`、`sub`、`owner`、`file`、`run`、`jti`、`exp`、`aud`），另加 `sensitivity`，是签发时文件的存储级别（`internal` 与缺省一样不写，同写票据）。有自己的有效期 `IDP_WORKSPACE_FILE_VIEW_TTL_MIN`，不设就等于读写票据的 `IDP_WORKSPACE_FILE_TICKET_MIN`。`Open()` 认 view，且要求 `File` 不为空 | 设计 2.4、14.5 第 8、13 条 |
| D40-2 | **签发：开关 `IDP_WORKSPACE_FILE_VIEW=on`（缺省关）。** 开了，`fileOptions` 给每个 `image/png`、`image/jpeg` 的附件再签一张查看票据，放进该条目新的可选字段 `viewTicket`；别的类型（含 webp，本批不做）不签。关着，`idp.host/attachments` 与 `idp.host/delivery` 与以前逐字节相同（测试用把随机票据遮掉后的字面串比较） | 设计 14.5 第 11 条 |
| D40-3 | **端点 `GET /internal/v1/files/view`。** 只收 view 票据；`/content` 现在拒 view（本来就只收 read，`ticket` 与 `spend` 拆开之后种类检查仍在）。验过签名与种类之后，**在 `SpendTicket` 之前**按存储的行检查：类型只有 png、jpeg（415）；大小不得超过 `IDP_WORKSPACE_FILE_VIEW_MB`（缺省 5，413；idp-host 的 `images.maxBytes` 必须与它相同）；存储的敏感级别高于票据里签的级别（403，缺省 internal）。所以被拒绝的请求不耗一次使用。通过之后 `SpendTicket`：运行已结束则 401 `TICKET_ENDED`（同 `/content`），使用次数按 `jti` 记在同一张表里（沿用 D27 的机制），上限 `IDP_WORKSPACE_FILE_VIEW_READS`（缺省 64）。次数上限**不是安全控制**，真正的边界是有效期与运行结束。取字节之后再核一次类型与大小；日志 `file.viewed`（租户、主体、文件、运行、大小、哈希，没有字节、没有票据）；被拒绝的记 `file view refused`（原因、不含票据） | 设计 2.4、14.5 第 7、13 条 |
| D40-4 | **读与查看分开计次**：读票据的上限仍是 `IDP_WORKSPACE_FILE_TICKET_READS`（缺省 1），查看票据用自己的上限；两种票据的 `jti` 不同，互不占用 | 设计 9 第 9 行 |
| D40-5 | **保留期覆盖最长的有效期。** `EndRun` 记的保留与清理器的 `TicketKeep` 都取 `files.Keep`（读写与查看有效期中最长的加一分钟）；跟随者的 `TicketTTL` 取 `Ticketer.Longest()`。这样运行结束之后，它的行不会在还有查看票据有效时被清掉。**注意**：跟随者是一个 goroutine，Workspace 重启之后，运行可能永远不会被标记结束；这时只靠有效期（RUNBOOK 照此写） | 设计 14.5 第 8 条 |
| D40-6 | **契约钉住升到 idp.telos.host 1.17.0**：`tests/contracts/idp.telos.host/1.17.0/`（1.14.0 的副本由 git 改名而来），`FileAttachment.viewTicket` 可选，格式同 `ticket`。**这份副本是在 HOST 的 1.17.0 登记之前，从 idp-host 的 1.16.0 加上这一个字段做出的**；它必须换成 HOST 登记的那份（`tools/platform.py matrix` 比对字节）。`TestHostContractPin` 加了一条：钉住的 `FileAttachment` 有 `viewTicket`；`TestViewTicketsAreIssued…` 把发出的选项对 1.17.0 的 `RunOptions` 校验 | 设计 14.5 第 11 条 |
| D40-7 | **部署顺序：先 HOST，再把开关打开；回滚 HOST 之前先把开关关掉。** 只认 1.16.0 的 HOST 对未知字段 `viewTicket` 回 422（`strict`），所以开关开着而 HOST 还是旧的，带 PNG、JPEG 附件的运行都会被拒 | 设计 5、14.5 第 11 条 |

**环境变量**：`IDP_WORKSPACE_FILE_VIEW`（`on` / `off`，缺省 `off`，别的值启动失败）、`IDP_WORKSPACE_FILE_VIEW_TTL_MIN`（缺省 = `IDP_WORKSPACE_FILE_TICKET_MIN`）、`IDP_WORKSPACE_FILE_VIEW_MB`（5）、`IDP_WORKSPACE_FILE_VIEW_READS`（64）。

**写测试的顺序与红**：测试先于实现，先在当时的代码上跑出红。单元：`TestTheViewTicketLifetimeIsItsOwn`、`TestKeepCoversTheLongestTicket`（`Ticketer.View`、`ViewTTL`、`Keep` 还不存在，编译不过）、`TestViewTicketsAreIssuedOnlyForImagesAndOnlyWhenSwitchedOn`（加了字段而不签发时：附件 0 没有 `viewTicket`）。集成（真实 PostgreSQL，一个容器、用完删掉）：`TestAReadTicketCannotViewAndAViewTicketCannotRead`、`TestAViewTicketServesOnlySmallImages`、`TestAViewTicketIsRefusedAfterItsRunEnded`、`TestViewTicketsAreCountedApartFromReads`、`TestAViewTicketAboveItsSignedSensitivityIsRefused`、`TestAnEndedRunsTicketRowOutlivesTheLongestTicket`，在只有 `Ticketer.View` 而没有端点时全部红（404）。`/content` 拒 view 那一句在实现前就是绿的（它本来只收 read），由移除行 2 钉住。

**移除行**（实现之后逐行做：拿掉控制，看测试变红，再恢复；全部做过）：

| 控制 | 拿掉 | 变红的测试 |
|---|---|---|
| `/view` 只收 view | 改成收 read | TestAReadTicketCannotViewAndAViewTicketCannotRead（另有四个测试也红：读票据在这里被当成查看票据用） |
| `/content` 拒 view | 放行 view | TestAReadTicketCannotViewAndAViewTicketCannotRead |
| 查看与读分开计次 | 查看用读的上限 | TestViewTicketsAreCountedApartFromReads |
| 类型检查 | 去掉 | TestAViewTicketServesOnlySmallImages |
| 大小检查 | 去掉 | TestAViewTicketServesOnlySmallImages |
| 先检查、后计次 | 先 `SpendTicket` | TestAViewTicketServesOnlySmallImages、TestViewTicketsAreCountedApartFromReads |
| 敏感级别检查 | 去掉 | TestAViewTicketAboveItsSignedSensitivityIsRefused |
| 票据里的级别 | 签发时不写 | TestAViewTicketAboveItsSignedSensitivityIsRefused、TestTheViewTicketLifetimeIsItsOwn、TestViewTicketsAreIssuedOnlyForImagesAndOnlyWhenSwitchedOn |
| `Open()` 要求 `File` | 不要求 | TestTheViewTicketLifetimeIsItsOwn |
| 运行结束即作废 | `SpendTicket` 不查 `file_runs_ended` | TestAViewTicketIsRefusedAfterItsRunEnded、TestAnEndedRunsTicketRowOutlivesTheLongestTicket |
| 查看票据自己的有效期 | 用读票据的 | TestTheViewTicketLifetimeIsItsOwn、TestKeepCoversTheLongestTicket、TestViewTicketsAreIssuedOnlyForImagesAndOnlyWhenSwitchedOn |
| 保留期取最长 | `Longest` 只看读票据 | TestKeepCoversTheLongestTicket、TestTheViewTicketLifetimeIsItsOwn、TestAnEndedRunsTicketRowOutlivesTheLongestTicket |
| 只给图片签发 | 每个附件都签 | TestViewTicketsAreIssuedOnlyForImagesAndOnlyWhenSwitchedOn |
| 开关 | 关着也签 | TestViewTicketsAreIssuedOnlyForImagesAndOnlyWhenSwitchedOn |

**没有测试的地方**：`cmd/idp-workspace/main.go` 把 `files.Keep` 与 `Longest()` 接到清理器与跟随者上，这条接线没有自己的测试（main 包没有测试）；`Keep` 与 `Longest` 本身有测试。`TestAViewTicketAboveItsSignedSensitivityIsRefused` 里"签发之后文件的级别被调高"一段，在表结构不让改时会跳过。**设计里有一处与实现不同**：设计 2.4 写缺省使用次数 8，第 14.5 第 7 条已改为 64，照后者。

## 35. D41：Workspace 自己记下每次运行带了哪些文件，和助手打不开哪些（2026-12-10 决策人委托维护方决定；配合 idp-host D226–D235 的 `idp.host/attachments.unopenable`）

起因：idp-host 在运行里写自定义事件 `idp.host/attachments.unopenable {refs: ["attachment:N"…], count}`，只给编号，不给名字；`GET /v1/threads/{id}/messages` 经 `agui.WithoutHost` 去掉每条消息的 `host`，所以页面重开会话时既读不到"这次运行有打不开的附件"这个标记，也不知道过去各问带的是哪些文件（用户气泡重载后没有文件条）。文件是 Workspace 的，发出去的清单也只有 Workspace 知道，所以由它自己记。

**事实（已核对 idp-host）**：`attachment:N` 是运行**留下**的附件列表里的第 N 个（`unopenableEvent` 里 `for i, a := range in.Attachments`，`"attachment:"+(i+1)`）；D43 扣下的文件不在这个列表里，所以 N 在有文件被扣下时**不等于** Workspace 发出的顺序。idp-host 对每个被扣下的文件写 `idp.host/attachment.withheld {ref, name, …}`，`ref` 就是 Workspace 给的文件 id。

| # | 决策 | 理由 |
|---|---|---|
| D41-1 | **表 `run_files`（迁移 0010）**：每个附件一行，主键 `(tenant_id, run, position)`；`position` 是发出时在 `idp.host/attachments` 里的位置（1 起，与 `fileOptions` 同序），另有 `subject`、`file_id`、`name`、`media_type`、`withheld`、`unopenable`。不存内容和票据，`file_id` 不设外键（文件会过期，这条记录跟着会话走）。行级安全同邻表；应用角色只能 SELECT、INSERT，和更新 `withheld`、`unopenable` 两列；只有擦除员角色能 DELETE | 位置按发出的顺序记，Workspace 不必知道 idp-host 扣下了什么 |
| D41-2 | **写在记录调用的同一个事务里**：`RecordInvocation` 在新插入一条成功的 `host.run` 调用时，按 `Invocation.Files` 写这些行（重放的请求不写，失败的派发没有运行，不写） | 运行号取自调用的结果；与调用同生同灭 |
| D41-3 | **跟随者记两样东西**：`idp.host/attachment.withheld` 的 `ref`（必须是 uuid），和 `idp.host/attachments.unopenable` 的 `refs`——只收 `^attachment:([1-9][0-9]?)$`，去重，至多 10 个，事件里别的字段（名字、`count`）一概不读。**读到事件就记**（不等一段事件流读完）：host 在创建运行时就写 withheld 事件，早于任何模型步骤，页面在运行中途重开时，记录里已经有哪个文件被扣下，才能把事件里的 N 对到正确的文件。写法是整体重算，可重复；两个空列表也要能写（空数组不能当 NULL 传，否则 `position = ANY(NULL)` 让 NOT NULL 的列更新失败，最常见的情形——只有一张表要标——就一行也标不上） | 事件是主机发的，字段逐个检查再留 |
| D41-4 | **编号怎么变回位置**：`MarkRunFiles` 取该运行的行，去掉 `withheld` 的，剩下的按发出顺序排，host 的 `attachment:N` 就是其中第 N 个；`unopenable` 记的是**发出时的位置**。所以有文件被扣下时映射仍然对，不需要显示"附件 N"来躲 | 选 (a) 的变种：不是猜，是用主机自己告诉的被扣下清单还原 |
| D41-5 | **标记在后台写，不拖慢收件箱。** 跟随者在调用记录之前就已启动（`follow` 在 `RecordInvocation` 之前），第一次记标记时行可能还没有。每个跟随者有一个写标记的 goroutine（`marker`）：读到什么就交给它，它在 `MarkRunFiles` 报 `found=false` 时隔 `MarkRetry`（缺省 1 秒）再试，共 5 次，期间新读到的也一并写；跟随者的收件箱事项（"等待确认"、"完成"）不等它，只在跟随者最后一步等它收尾。仍没有行只记一行日志（运行号和个数） | 不改启动顺序，不动收件箱事项的写法 |
| D41-6 | **API（加法）**：`GET /v1/workspaces/{ws}/threads/{thread}/runs` 对带过文件的运行多给 `attachments: [{position, name, mediaType, withheld?}]`（按发出顺序，含被扣下的；被扣下的带 `withheld: true`，没有就不写，页面据此把一个仍在跑的运行事件里 host 的 N 还原成位置）和 `unopenable: [position]`；没带过文件的运行两个字段都没有。读行时按调用者的 `subject` 过滤，别人的运行拿不到；名字是成员的数据，日志里没有 | 与运行本身同样按所有者；页面重载后用它画文件条和提示 |
| D41-7 | **删除与擦除**：删会话时 `Clean` 删这些运行的 `run_files`；擦除主体时 `files` 域按 `subject` 和按该主体的运行删（计入该域的数目）。擦除的验证（`verifySubject`）读所有表的文本列，找**等于主体标识的文本**，所以 `run_files.subject` 会被它扫到（行不删就验证失败）；文件名里的字不属于它的匹配，那一项由集成测试里用带口令的文件名扫全库来盖 | H6 |
| D41-8 | **契约**：不改 `idp.telos.workspace` 的模式。线程的运行是 idp-host 的对象，Workspace 原样转发，只在 `api/openapi.yaml` 里把两个新字段写进该路径的说明（加法）；若以后要给它一个模式对象，下一个版本是 1.8.0 | 没有可以更新的对象定义 |
| D41-9 | **host 的 N 不是任何保留下来的文件时**（记录对不上）：存成运行文件列表**之后**的位置（`文件数 + (N − 留下的个数)`），放在运行第一行的 `unopenable_extra`（迁移 0011），API 把它并进 `unopenable`；页面实时的算法一样，所以重载前后都说"附件 N"（同一个 N） | 实时页面不丢，重载也不丢，两边一致 |
| D41-10 | **正在删除的会话不写行**：`insertRunFiles` 与 `PutItem` 一样，先取会话锁与运行锁，再看 `run_tombstones` 与 `thread_deletions`，有就不写 | 删除作业要么看到这些行并删掉，要么这里看到墓碑 |
| D41-11 | **读按主体和工作空间两个条件**：`RunFilesOf(tenant, workspace, subject, runs)`；这是在所有权检查之外的第二道 | |

**写测试的顺序与红**：测试先于实现：`TestTheFollowerReadsWhichFilesWereWithheldAndWhichPositionsAreUnopenable`、`TestTheFollowerRecordsThemOnTheRunAndWaitsForTheRunsRowsToExist`（`outcome.withheld` 还不存在，编译不过）；集成（一个 PostgreSQL 容器，唯一名字，用完删掉）：`TestRunFilesAreRecordedMarkedServedToTheOwnerAndDeletedWithTheConversation`（含 host 扣下第 2 个文件、host 的 `attachment:2` 是发出的第 3 个）、`TestRunFilesAreWrittenOnceAndOnlyForARunThatStarted`，并把 `TestH6SubjectErasureLeavesNothingInAnyTable` 的主体换成带一个文件名里有口令的附件的会话。

**移除行**：删会话时不删 `run_files`（`TestRunFilesAreRecorded…` 红）；擦除时不删（`TestH6SubjectErasureLeavesNothingInAnyTable` 红）；标记时把空列表当 NULL（`TestMarkRunFilesStoresEveryCombination…`、`TestTheFollowerMarksAnUnopenableOnlyRun` 红，主测试也红）；`RunFilesOf` 去掉 `subject` 条件或 `workspace_id` 条件（主测试里按 carol 和另一个工作空间的查询红）；去掉对正在删除的会话的检查（`TestRunFilesAreNotWrittenForADeletedConversation…` 红）；标记等到一段事件流读完才写（`TestAWithheldFileIsMarkedAsSoonAsItsEventIsRead` 红，卡住）。

**没有做的**：跟随者丢了（进程在运行中重启）就不会再读那段事件流，标记留空，页面不显示提示（文件条仍在）。（第 14 批起，补上事项的结局时一并补标记，见 D73。）

## 36. D42：文件名规则与不显示字符的共用测试向量（第 4 批，2026-12-21 决策人委托维护方决定；设计在平台仓库 `docs/adr/name-vectors-design.md`）

**D42 Workspace 对着沙箱的向量测试 `SafeName`。** `internal/files/testdata/names.json` 是 idp-sandbox `internal/files/testdata/names.json` 的逐字节复制（idp-sandbox D69）；`internal/files/names_vectors_test.go`：`TestTheNotShownSetIsTheSharedOne`（用 `displayControl` 穷举）、`TestSafeNameFollowsTheSharedVectors`。Workspace 没有 ExportName，不测它。

**方法。** 三个仓库各自对 0 到 0x10FFFF 的全部码位（不含代理区 D800–DFFF，Go 字符串放不进去）穷举自己的"不显示"判定，与沙箱生成的 `names.json` 里的 25 个闭区间比；`safeName` 70 条、`exportName` 45 条向量逐条比。向量文件由沙箱 `go test ./internal/files -run TestNameVectors -update` 生成，平时该测试断言沙箱的实现等于文件；HOST 与 Workspace 各存一份逐字节相同的复制，平台的 `GOLDEN_PAIRS`（`tools/platform.py check`）逐字节比较。

**实际结果：没有不一致。** 三个实现的"不显示"判定本来就是同一个表达式（Unicode 的 Cf、Other_Default_Ignorable_Code_Point、Variation_Selector 三个属性之并），穷举结果相同；截断、修剪、`document`、`.` 与 `..` 的结果也相同。取并集的规则（设计 2.4）因此没有改任何一个码位，也没有改任何一条名字规则；改动前后的码位集合相同，没有普通名字因此被拒绝或改变（带 VS16 的 emoji、ZWJ 连接的 emoji 序列在 D253 起就已被去掉选择符与连接符，向量里用 `heart`、`family` 两条固定下来）。

**移除行（已跑）：** SafeName 保留 `|` → `TestSafeNameFollowsTheSharedVectors` 红（`a:b*c?d"e<f>g|h.txt` 一条）；恢复后绿。

## 37. D43–D49：对话里显示智能体发来的界面（第 8 批，2026-12-22 决策人委托维护方决定；设计在平台仓库 `docs/adr/workspace-surface-rendering-design.md` 第二版，配合 idp-eii 4264de7 与 idp-host 契约 idp.telos.host 1.20.0）

| # | 决策 | 理由 |
|---|---|---|
| D43 | **范围：只显示 `a2ui-surface`，不交互，放在对话里。** 修订 D38：`activityType` 恰好是 `a2ui-surface` 的快照显示出来，其他活动照旧忽略。D31-4（放会话里还是单独面板）仍未定，**本批放在对话里**：助手这一轮里一个整宽的块，一轮一个。没有 `userAction`、不新建运行、交互不产生网络请求；滑块与表单显示成只读的值，按钮 `disabled`。 | 改参数与发起动作是第 9 批，和数据刷新一起 |
| D44 | **依赖与副本（修订 D31-3）。** `@a2ui/react` 0.16.1、`@a2ui/web_core` 0.16.1、zod 3.25.76 写死；传递依赖 20 个，版本与完整性值同 idp-eii `lab/renderer-trial/package-lock.json`（`test/surfaceTree.json` 钉住，测试比对）。`@idp-eii/*` 没有发布，所以 D31-3 的"钉住版本、带完整性"改用逐字节副本实现：`apps/web/src/surface/vendor/`，`SOURCE` 写明提交与每个文件的 sha256，`scripts/update-idp-eii.sh` 从 git 对象生成；`vectors.json`、`golden.json` 只给测试用，构建检查保证它们不进产物。**装依赖时的注意**：直接 `npm install` 会取到 `@a2ui/markdown-it` 0.2.7，它的 peer 依赖把 `web_core` 0.19.0 与 zod 4.6.7 也装进来，与审查过的树不同；现在的锁文件按审查过的版本写，重新解析依赖后要让这条测试通过。 | 路径依赖不可重现；复制可以逐字节比对 |
| D45 | **渲染前的三项检查，全过才渲染。** 信封照 `agui.Decode` 逐键移植（事件与每一层都是恰好这些键，≤ 256 KiB，`currency`/`minorDigits` 在表内且一致、要么都有要么都没有）；组件图用副本里的 `validateNodes`；数据模型：根是对象、键是目录路径、类型按路径类型、行恰好四个字段且 ≤ 1000、**组件图绑定的每条路径都要有值**。不用 idp-eii 的 `validateData`：它要求八个字段全在、行不超过 500，而真实快照只带绑定到的路径（黄金文件里有 `{}`）、源最多 1000 行。后台跟随器见到界面快照的运行，事项摘要写固定的"生成了一个界面"，不带组件图与数据（修订 D38-1）；之后失败的运行照旧写失败。`RUN_ERROR` 之后页面去掉界面块。 | 官方处理器接受混入字段（能改读屏念的内容）与多个多余的键，数据它根本不校验 |
| D46 | **官方渲染器只经一个适配文件**（`render/adapter.tsx`，`createBinderlessComponentImplementation`），15 个组件是纯函数；目录与实现是模块级单例，每条快照一个 `MessageProcessor`。字符串只当文字；无障碍名称是 Workspace 的固定文字，标签通过不显示码位检查才拼在后面；不显示码位用第 4 批的共用集合（`notShown.ts`，测试对着 `names.json`）。金额从整数的十进制字符串按快照的 `minorDigits` 排版，不做除法、不用 `Intl`。出错只留在这个块里：`try/catch`、错误边界、绘制期间一个 `window` 的 `error` 监听（只认带 `error` 对象的事件）。 | 每新建一份实现就多一个全局自定义元素 |
| D47 | **主包里只有 `SurfaceBlock`**；校验、官方包、副本、组件在按需加载的代码块里，加载失败显示"界面组件没能加载，请刷新页面"。块是 `role="group"`（名称"界面"）、`aria-live="off"`，只有一行 `role="status"`。历史里界面消息只是占位：按 `act_<runId>` 里本对话的运行号用现有事件接口重放，各自 `AbortController`，按运行号写回，最近 3 个自动、更早的点按钮，标"数据截至 <运行结束时间>"；取不到显示"这个界面的数据已不可用"。数据只在内存。`make test-web-build`（CI 一步）：主包静态依赖里没有渲染器，gzip 不超过基线（`apps/web/scripts/size-baseline.json`，27c02e1 上量的 113942）加 3 kB。 | 大多数对话没有界面 |
| D48 | **`npm audit --omit=dev` 进 CI，高危与严重拦下**，放行清单带日期，过期即红（不管通告还在不在）。现在只有一条：**GHSA-mrhx-c7xc-m3w5（zod < 4.6.6，高危），放行到 2027-01-19**（D124 延到 2027-04-19）。~~`@a2ui/react` 0.17.2 才换到 zod 4，2027-01-05 满两周；到期前升级并重跑本批全部测试。~~（不成立了，见 D124）在那之前：输入到 zod 之前已限在 256 KiB、64 个节点、1000 行，最坏是成员自己的标签页卡住。 | 不把刚发布、没人试过的版本带进来，也不让通告没人看见 |
| D49 | **留下的风险。** (1) 界面绘制期间页面上任何别处的未捕获错误也会让这个块显示"无法显示"（宁可不显示）。(2) 不显示码位的共用集合不含控制字符（Cc）与 U+2028/2029，它们在文本节点里不会改变顺序或隐藏别的字，这里不另加规则。(3) 恢复依赖 HOST 的运行事件还在；事件没了只能说不可用。(4) CSP 仍有 `style-src 'unsafe-inline'`。(5) 契约副本 1.20.0 取自 idp-host 尚未提交的工作区，HOST 提交并登记后要用 `tools/platform.py matrix` 比对字节。 | |

**测试与拿掉实验**：攻击表 R1–R20（R7 由平台的浏览器路径验）在 `apps/web/test/surface*.test.ts(x)`、`auditCheck.test.ts`、`internal/runs/runs_test.go`。十二条拿掉实验全部变红：R1 `Text` 改用 `dangerouslySetInnerHTML`；R2 换回 `[\p{Cc}\p{Cf}]` 的正则；R3 信封放过多出的键；R4 去掉 `validateNodes`；R5 去掉数据检查；R6 渲染器改静态 `import`（构建检查红）；R8 出站监听器发请求；R10 金额除以 100；R12 去掉"数据截至"；R13 恢复按位置写；R14 共用一个处理器；R15 去掉错误边界。

## 38. D50–D52：界面组件的默认样式（第 10 批，2026-12-22 决策人要求单独立一批；设计在平台仓库 `docs/adr/workspace-surface-polish-design.md`）

| # | 决策 | 理由 |
|---|---|---|
| D50 | **好不好看由组件的默认值保证，模型只决定放什么、怎么排。** 组件没有任何外观属性，不设属性、随便组合都要像产品的一部分。`Column` 与 `Card` 里相邻的指标（金额、比率、只读目标）由代码归成一行；卡片套卡片、整块就是一张卡片时不再画框；同一层只有一个最重的标题。样式在 `apps/web/src/surface/render/surface.css`，由 `SurfaceView.tsx` 引入，vite 产出代码块自己的样式文件；主样式表只留外框、提示条、骨架与 `surface-sr`。类名是代码里的字面量，由代码或校验过的数字选；几何量是 SVG 属性里的数字；没有 `style`。构建检查加三条：界面有自己的样式文件、主样式表里没有 `.sf-`、主样式表 gzip 不超过基线（b05ddf9 上量的 4242）加 0.5 kB。 | OpenAI 的工程文章：组件不设属性就要好看，默认值好，模型要做对的决定就少 |
| D51 | **只对眼睛隐藏的与只对读屏隐藏的。** 视觉隐藏（`surface-sr`：一个像素的框，不是 `display: none`，读屏与按角色查找都还在）：正常时的状态行"界面已显示"、骨架里的说明、图表切成表格后表格的 `<caption>`（图表标题已经写着）、图例里的间隔点。`aria-hidden`：图标、只读目标的刻度、条形图两侧的名称与数值（同一行 SVG 的 `<title>` 已经念全）。出错的三种状态是可见的提示条。角色、名称、文字同第 8 批；新增的只有复核清单的标题（排在提示之前，表格的 `<caption>` 随之只给读屏）、空表的"没有符合条件的运单"、图上的数值，以及表格外可滚动的 `region`（名称取自 `<caption>`，不拼字符串）。"数据截至"的时间改成 `<time>`、固定 `zh-CN` 格式。 | 平台的 U2 路径按角色与名称找东西 |
| D52 | **对比度由测试从样式表算出来，画廊只给人看。** `surfaceContrast.test.ts` 读两份样式表与两套主题的变量：界面规则里写的每个文字色在界面用到的每种底色上 ≥ 4.5:1，图形与控件边界在卡片上 ≥ 3:1，也不许用 `opacity` 等它看不见的写法。`--muted` 在浅色的 `--soft` 上不到 4.5:1，所以界面块内用派生的 `--sf-quiet`，不改全局变量。`apps/web/scripts/surface-gallery.mjs <目录>` 用生产构建和无头浏览器走真实路径（只替换 API），两套主题、两种宽度各拍一张；它是审看工具，CI 不跑、不比对截图。 | 截图比对会因字体和浏览器版本变红，却看不出好坏 |

**与设计数字不同的地方**：条形图用百分比几何而不是 `viewBox`（`viewBox` 缩放时文字跟着变小，390 宽时看不清）；指标用单独一层网格而不是直接放在 `Column` 的网格里（表格横跨整行时 `auto-fit` 不会收起空列，三张卡右边会空一格）；单独一个指标最宽 320；数值 26 号是上限，卡片窄或数字长时按卡片宽度缩小，不让数字断行；行多时表格与图表在自己的区域里滚动（最高约 460），表头才固定得住；骨架是一行三块加三条横条，约 200 高：历史恢复时界面块只有运行号，不知道界面长什么样（组件图不进页面，D47），所以只有一种形状，取小界面与大界面之间；窄屏只画一块。表格还有列没露出来时，那一侧有一道阴影（纯 CSS：阴影固定在边上，卡片色的遮挡随表格滚动），所以行的底色都是半透明的；很长的运单号与航线在格子里换行，金额不换行。没有币种的旧快照，表格与图表只写整数，说明在表格下方、图例里各说一次，指标卡仍写在数值旁边。设计里几句与第 8 批不同的文字（"正在加载界面…"、"在表格里选一行查看明细"）没有采用，沿用第 8 批的。

**测试与拿掉实验**：`surfaceLook.test.tsx`（结构；同一界面用普通字与恶意字符串各画一遍，元素、类、属性必须逐个相同）、`surfaceContrast.test.ts`。拿掉三条都变红：航线拼进 `className`（五条字符串用例红）；`--sf-quiet` 换成更淡的颜色或直接用 `--muted`（对比度红）；正常状态下状态行可见（结构红）。

## 39. D53–D57：界面数据的刷新与成员改参数（第 9 批，H8，2026-12-22 决策人委托维护方决定；设计在平台仓库 `docs/adr/surface-refresh-design.md` 第二版，以它为准；配合 idp-eii 4896d8b 与 idp-host 契约 idp.telos.host 1.21.0；契约 idp.telos.workspace 1.7.0 → 1.8.0）

| # | 决策 | 理由 |
|---|---|---|
| D53 | **两条中继路由，刷新重新过一遍 `invoke` 的门。** `POST /v1/workspaces/{ws}/runs/{run}/surface/refresh` 与 `GET …/surface` 转给 idp-host 的同名接口。都先过 `owned()`（本人在这个工作区发起的运行，答复与事件路由相同，在读请求体之前就定了）；`POST` 再按那条调用记录里的应用与动作过 `invoke` 的三道门——应用已安装且安装的发布件仍是已发布、动作还在而且成员的角色允许、成员没被擦除——两边用同一个函数 `actionOpen` 与 `notErased`，拒绝时请求到不了 HOST。**`GET` 不过这三道门**：它不取新数据，读的是 HOST 已经替这位成员存下的那一份，和运行事件是同一类内容，所以沿用事件路由的规则；应用撤回之后，成员仍能看到自己看过的，不能再拉新的。HOST 对本人的运行回 404（没存过，或已经没有）时这里回 **204**：那是正常的答案，不是失败，浏览器的控制台里就不会每个界面留一条 404；没过 `owned()` 的照旧 404。`POST` 超时 50 秒（HOST 自己限 45 秒，服务端写超时 60 秒），`GET` 用中继的常规超时。不留调用记录、收件箱事项，对话列表不变；日志一行：运行号、成员、结果代码，没有值。 | 刷新是经这个应用替成员再取一次数，和发起时一样要有资格；攻击表 F2、F14 |
| D54 | **请求体在这里严格读、重新写。** 恰好一个键 `set`，值是整数或 `null`；重复键（转义写法也算）、多余的键、`30.0`、`3e1`、字符串、2^53 以外、超过 16 个路径、超过 4 KiB、结尾还有内容，一律 422 `surface.set_invalid`（和 HOST 同一个代码，页面只认一种说法），说法里不重复请求体的任何内容。发给 HOST 的是解析结果重新编码的字节，键有序。HOST 的状态与 `error.code` 原样带回；5xx 带代码时也保留代码与状态（`surface.fetch_failed`），但说法是 Workspace 自己的；HOST 的 401 变成 403 `DELEGATION_REFUSED`：那不是成员的会话失效，也不能用 `FORBIDDEN`——在这里它是角色那道门的代码，页面按代码选说法。契约 1.8.0 加 `SurfaceRefresh`；答案是 HOST 的 `SurfaceView`，不重新定义。 | 不把没看懂的字节交给下游；攻击表 F3 的 Workspace 一半、F15 |
| D55 | **浏览器只发这两个请求，结果按运行号补进块里。** 归约器把 `idp.host/surface.bound` 原样放进它前面那个界面块（`bound`），由代码块里的 `boundOf` 严格读：`refresh` 恰好是 `true` 且有 `inputs` 才能刷新；输入要是整数、路径要是目录里的目标路径、上下界都在，再与目录的 0 到 50 取交集。没有时间的界面（运行还没结束）不能操作，HOST 也只刷新已完成的运行。`POST` 的体只有成员在控件上设的值：待应用的值只由控件的事件写入，从不取自数据模型；普通刷新是 `{"set":{}}`，待应用的值留着；"应用"发自己那个路径，预览按钮发全部待应用的，被接受之后不再重发。**还原**：数据是按成员设的值取的，"应用"旁边就有"还原"，发 `{"set":{"<路径>":null}}`，回到模型选的或缺省的；没应用的值一并放弃。什么时候出现只看 `bound`：`sources[].params` 里有任何一个来源是 `member`。`bound` 不说参数对应哪个路径，这里不猜，所以有两个可设的路径时两边都会出现（现在只有一个）；多按一次对没设过的路径没有影响。答案要过三关才用：`messageId` 等于这个块的、整套 `checkSnapshot`、时间能读。结果从不经过轮次的事件归约器。失败时原界面不动，下面一行说法；422 说在控件旁边；`superseded` 不提示，改读 `GET`；三道门的拒绝（`APP_REVOKED`、`APP_NOT_INSTALLED`、`ACTION_NOT_FOUND`、`FORBIDDEN`、`SUBJECT_ERASED`）说"你已不能通过这个应用刷新数据"，只看代码、不解析说法。恢复历史也先问 `GET`，204 或任何失败都退回读原运行的事件（时间写的是那一份的，不会冒充新的）。每次刷新一个 `AbortController`，块卸下就中止。 | 设计 §2.4；攻击表 F15、F16、F18、F20、F21 |
| D56 | **界面状态在快照之外。** 代码块里的 `SurfaceView` 不随快照重建，存 `{选中的运单, 排序与图表/表格（按节点 id）, 待应用的值（按路径）}`，每来一条快照对一遍。官方处理器仍是每条快照一个。新快照**先藏着画好，画成了才换**：官方渲染器在挂上之后才出内容，直接换会空一帧、页面跳一下；画不成（校验过了、渲染却抛错）时旧的还在，算刷新失败。换的时候把表格的滚动位置与键盘焦点放回原处：控件按它在控件里的次序找（"还原"做完就没了，焦点留给它的控件），运单按文字找（组件图没变）。 | 成员正在做的事不因为数据更新而丢；攻击表 F16、F17 |
| D57 | **控件与读屏。** 滑块是原生 `input[type=range]`，不画自己，盖在一张 SVG 上（几何仍是 SVG 属性里的数字，没有 `style`，各浏览器一个样）；表单是 `input[type=number]`，填的不是范围内的整数时旁边说明，并撤回之前设的值，免得预览按钮把看不见的值发出去。名称是固定的"调整目标""填写目标""应用"加标签（能显示时）。发请求的按钮用 `aria-disabled` 而不是 `disabled`：`disabled` 会让焦点掉回页面。**刷新的结果只念一次**：成功由块里唯一的 `role="status"` 说"数据已更新，截至 <时间>"（带时间，所以连续两次成功是两段不同的文字，都会念）；失败是一条可见的 `role="alert"`，状态行不动。有控件的那一行指标卡按各自的高度靠上（`:has(.sf-apply)`），没有控件的行与第 10 批逐像素相同。 | 设计 §2.4 与第 10 批的规则（D50–D52）照旧 |

**知道并接受的**：(1) 拖着滑块的那一刻新数据到了，拖动会断（组件按快照重建），已经拖到的值还在。(2) 三道门看的是现在安装的那个发布件：动作若已改指向另一个智能体，门仍会过，其余由 HOST 的"仍是这个智能体当前的发布件"决定。(3) Workspace 前面的代理要容许 `POST …/surface/refresh` 等 50 秒，否则成员看到的是刷新失败，而 HOST 可能已经存下了结果。(4) HOST 自己回的 403 `FORBIDDEN`（成员没有 HOST 的角色）与角色那道门同一个代码，说法也相同。

**测试与拿掉实验**：`internal/api/surface_test.go`、`tests/integration/surface_test.go`、`apps/web/test/surfaceRefresh.test.tsx`（真的页面与客户端，只有网络是替身，记下每个请求），`surfaceLook.test.tsx` 的恶意字符串一组加画了可操作、被拒、失败、进行中四种状态。拿掉后变红：三道门（F14）；转发客户端的字节而不重新编码；把数据里的值放进请求体（F15）；刷新失败时去掉界面块（F16）；状态放回每条快照的组件（F17）；不比对 `messageId`（F21）。

**契约副本**：`tests/contracts/idp.telos.host/1.21.0` 取自 idp-host 尚未提交的工作区，HOST 提交后要逐字节比对。idp-eii 副本升到 4896d8b，变的只有 `SOURCE` 与只给测试用的 `contract/golden.json`。

## 40. D58–D63：对话区的排版（第 11 批，2026-12-22 决策人指出对话界面不专业；设计在平台仓库 `docs/adr/workspace-conversation-typography-design.md`）

| # | 决策 | 理由 |
|---|---|---|
| D58 | **对话区有一栏阅读栏。** `.chat-main` 上两个宽度：`--read` 48rem（文字、卡片、提示、成员的气泡、输入框），`--wide` 64rem（只给界面块；出错或待点开的界面块仍在阅读栏里）。用 rem，字放大时栏跟着变宽。回答是三列网格，内容在中间一列，界面块跨三列；没有加包裹元素，滚动条仍在面板边上（两侧都留出它的宽度，栏与输入框才对得齐）。输入区只多一个 `composer-box`：文本框、附件、按钮在一个框里，提示在框下。 | 原来一行一百多个汉字 |
| D59 | **字号按标题的层级拉开，元素的层级不动。** `#` 仍从 `h3` 起（回答是页面里的一节）；22、19、17、16 像素，粗体与标题 600，正文 16 像素、行高 1.75。标题与它下面的内容之间只有标题自己的下边距，上面的留白大得多，看得出它管哪一段。**横线后面紧跟标题时不画出来**：模型爱在每节之间放横线，标题上方的留白已经分了节；元素还在（读屏仍有分隔符），只是没有线、没有高度，不用 `display: none`。深色主题的正文在 `.md` 里派生得暗一档，标题用 `--ink`。表格外包一层 `md-table`，自己横向滚动。收件箱的摘要也用 `.md`，保持原来的字号与疏密。 | 好不好看在渲染层的默认值里（同 D50） |
| D60 | **引用编号是行内的小标签，名称与行为不变。** 不再是上标；已列出的是中性色，其余三种用 `--warn` 的淡底，另有边线区分（未列出是虚线，未核实与冲突是实线加粗），不只靠颜色。方括号留在文本里但字号为 0：复制回答时仍是 `[40]`，读屏念的 `aria-label` 一字未改。类名、`data-cite`、`data-status`、角色、点击与聚焦都没有动。 | 上标方括号零碎；平台的 U1、P4 依赖名称 |
| D61 | **测试与画廊。** `conversationLook.test.tsx`：结构；把敌意字符串放进 Markdown 的每个位置、成员消息、工具名与参数与结果、来源的标题与位置，和普通字的渲染逐个元素比，类、属性必须相同，没有 `style`。`surfaceContrast.test.ts` 扩到回答、引用标签与成员气泡。`apps/web/scripts/conversation-gallery.mjs <目录>` 是审看工具（21 种对话、两套主题、三种宽度），CI 不跑；要看到成员看到的字体，用 `FONTCONFIG_FILE` 指一份带 Segoe UI 与微软雅黑的配置。**主样式表的基线重记**：4242 → 5236 → 5740（gzip；7816253 上实际是 4367；第二个数是加上 D62、D63 之后），因为对话的样式本来就属于主样式表；允许再涨 0.5 kB、界面的样式不许进主样式表、主包 JS 允许比基线多 3 kB 都不变。**主包 JS 的基线也重记**：113942 → 114504（gzip），加的 562 是本批的对话代码（7816253 上 116274，加上本批 116836）；这个上限防的是界面渲染器进主包，不该由对话代码占掉。 | 截图比对会因字体变红，却看不出好坏 |
| D62 | **来源列表与提示。** 每条来源是一行标题加一行出处：编号用回答里同样的标签，标题一行、放不下用省略号，种类与是否引用是右边的小标签（文字说明含义，颜色只是重复），域名、读取时间、地址是第二行的小字，地址由样式表截断，文字与 `href` 不变。只用网格摆放，文档里的次序、文字、角色不变；窄屏地址另起一行；知识库来源的"打开""报错"在第三行。编号冲突整条是淡琥珀底、文字说全。跳到来源时整条有 2 像素的焦点框。**提示按代码给的级别上色**：`info` 是中性的，`warn` 才是琥珀色；"没有来源的编号"加上 `warn` 类，"请核对的编号"（`mild`）是虚线框，与那个编号的标签一致。附件按钮的 📎 换成代码里画的 SVG，名称不变；文件名前的 📎、📄 是可见文字的一部分，没有动。 | 第一轮之后，页面上最弱的是这几处 |
| D63 | **表格里的数字不断行、靠右。** 渲染器用一条固定规则判断单元格是不是数字：去掉两头的强调符号和后面的引用编号，不超过 24 个字符，符号、货币（符号或固定的 17 个代码）、带逗号与点的数字、百分号或万、亿、元；外面可以有括号。是数字的加 `md-num`（不断行）；一列里除空白与 `—`、`N/A` 外全是数字，整列连表头加 `md-right`（靠右）。日期、"31 天"、"SKU 1001" 不算。只有这两个类名，都写在代码里；单元格的文字只进文本节点。 | 金额断成两行很难读；逐格靠右会让混合的列参差不齐 |

**与设计数字不同的地方**：链接保留一条淡的下划线（浅色主题的 `--accent` 是深蓝，只靠颜色在正文里认不出链接），悬停时变实；标题的下边距略大（0.55、0.5、0.4em），因为其后段落的上边距不再叠加；标签最窄 20 像素、上移 1 像素，和汉字的中线对齐；表格 14 像素，窄屏上单元格最宽 12em、表格横向滚动；引用块的竖线比 `--line` 深一档；引用编号的淡底上文字用掺了 `--ink` 的 `--warn`，小字用掺了 `--ink` 的 `--muted`（原色不到 4.5:1）。**成员的气泡改成 `--me` 的淡色**（浅色主题里掺 6%，深色 55%，字用 `--ink`）：原来一段长消息是一整块深蓝，比回答还重；附件标签在上面原本是白字白底，看不见。

**留下的**：微软雅黑只有 400 与 700 两种字重，600 的汉字在 Windows 上仍用 700 画（拉丁字母用 Segoe UI Semibold），只能靠降低深色正文的亮度缓和。行末放不下时引用标签会单独落到下一行：断行的机会在它前面的空格或句号之后，只用样式表去不掉，要么往文字里加不断行的字符，要么把前一个字和标签包在一起，都没有做。

**拿掉实验**：标题的文字拼进 `className` → 九条字符串用例全红；`.md` 的字色换成更淡的 → 对比度红；单元格的文字拼进它的 `className` → 字符串用例与单元格用例红。

## 41. D64–D67：外壳与各页面的样子（第 12 批，2026-12-22；设计在平台仓库 `docs/adr/workspace-shell-polish-design.md`）

| # | 决策 | 理由 |
|---|---|---|
| D64 | **全应用一套基础组件，写在主样式表开头的一段里（`the base components`）。** 按钮四种：不带类名的是主要按钮，`secondary` 描边，`ghost` 平时没有边，`danger` 与后两种合用；高 32，表格里 28，圆角 8，字号 14。输入、下拉、日期同高同边线。种类与状态的标签一套（`kind`、`prio`、`entity`、`state`、连接的 `status`）：种类中性，状态四种淡底，文字说明含义，颜色只是重复。分段切换靠 `role="tab"` 与 `aria-selected` 上色。卡片、表格（外包一层 `.table`，自己横向滚动，操作列固定在右边）、空状态（`.empty`）、表单行（`.field`）各一套。派生的颜色都在 `body` 上：`--quiet`（小字；`--muted` 在 `--bg`、`--soft` 上不到 4.5:1）、`--edge`（控件边界，3:1）、`--tint`（选中）；第 1–3 行的变量没有动。对话正文里的按钮（允许、拒绝、下载、去连接、重试、停止、报错）也是这一套，高 28（停止 24）；输入框里的控件、正文里的输入与界面块里的按钮保持 D50–D63 的尺寸，用一小段样式写明。一组里只有一个主要按钮：事项的第二个动作起是次要按钮（按次序，不按名称），"归档"、"撤回"、"移除"、"删除"是安静按钮，"删除全部"是红字的次要按钮。 | 好不好看在默认值里（同 D50、D59）；原来每页各写各的 |
| D65 | **外壳与版心。** 顶栏 48 像素，两套主题都是深色，控件用掺了 `--navy` 的白色画。导航是一排文字，当前项加深、加粗、底下 2 像素 `--accent`，由 `aria-current="page"` 说明，不再用 `active` 类；窄屏横向滚动。除对话与应用框架外，所有页面在一个 `.page` 里：居中，最宽 64rem，左右 24；空的时候（对话页）不占地方。没有加页标题：原来没有，文字不改，导航的当前项就是页名；原有的说明句作导语（`.lead`）。对话侧栏的当前会话有底与左侧色条。**发起页的字段标签**：输入模式的属性有字符串 `title` 就显示 `title`，否则显示属性名（代码里原来就是这样，这次用测试钉住）；卡片分左右两栏，左边是什么，右边是表单。**图标**（☰、☀/☾、＋）换成代码里画的 SVG，`aria-hidden`、`currentColor`，按钮的可访问名称不变（"＋ 新对话"的"＋ "留在只给读屏的 `span` 里）；工具卡片的 ✓ × ◌ ⏸ ▾ ▸ 也换了（原来就是 `aria-hidden`，没有测试或浏览器脚本读它们，状态另有文字）。文件名前的表情是可见文字，没有动；附件标签上移除按钮的 × 属于输入框，没有动。 | 宽屏上右边空一大片；当前项像一个按钮 |
| D66 | **测试、画廊与基线。** `shellLook.test.tsx`：结构；十种页面片段（事项、已结的事项、文档行、报错、成员、版本与安装、会话、发起、记忆、连接）各放六条敌意字符串，和普通字的渲染逐个元素比，类与属性必须相同，没有 `style`。`surfaceContrast.test.ts` 扩到这一段样式：每个文字色在 `--bg`、`--card`、`--soft` 上，成对的在自己的底上，顶栏的在 `--navy` 上，控件边界、当前项的线与焦点框 3:1。文档状态的淡底由四个写在代码里的类名选，状态字符串本身从不进 `class`。`apps/web/scripts/shell-gallery.mjs <目录>` 是审看工具（32 种、两套主题、两种宽度），CI 不跑，但会说出哪一页横向滚动。**主样式表的基线重记**：5740 → 7695（gzip），因为这些样式本来就属于主样式表；允许再涨 0.5 kB 不变。**主包 JS 的基线也重记**：114504 → 115209，加的 705 是外壳的代码（116934 → 117639），不该占界面的额度；允许比基线多 3 kB 不变，还剩 642 字节。 | 同 D52、D61 |
| D67 | **外来的值只在固定的表里挑类名，自己从不成为类名。** `src/classes.ts` 的 `lookup(表, 值)`：不在表里的值没有类名，`constructor`、`__proto__` 也不在表里（用 `Object.hasOwn`）。原来直接拼进去的有两处：事项的 `priority`（`p-…`，来自服务端），提示条的 `level`（来自框架里的第三方应用，`ui.notify`，可以是任何字符串）；连接的状态原来查表但没有挡住原型上的属性，`constructor` 会把一段函数源码写进 `class`。文档的状态与转换状态也走同一张表。显示用的文字表同样改用 `lookup`：`kind` 为 `__proto__` 的一条事项原来会让整页停止渲染。对话里的运行状态、工具状态、提示级别与上传结果是代码自己定的有限几个值，没有改。**"进行中"有自己的颜色** `--run`（浅色主题由 `--accent` 掺一种亮蓝，深色就是 `--accent`），加一个小圆点：浅色的 `--accent` 是深蓝，和中性标签分不清；用在事项、转换（排队中、转换中）、上传中与工具卡片的"调用中"。**手机上的文档表**：状态列与操作列都固定，不用横向滚动就看得到状态；只用样式表，没有重复文字，表格的语义不变。 | 服务端与第三方的字段都不可信；`class` 决定样子，不该由它们写 |

**与设计数字不同的地方**：卡片的脚是一行：小字在左、按钮在右（设计是上下两行），文档里的次序不变，一条省一行高。"归档"用安静按钮而不是次要按钮：十几条事项各有两个描边按钮太吵。未读用标题前的小圆点与加粗，不再用左边 4 像素的色条（配 12 的圆角不好看）；紧急与高优先级由它们自己的标签上色。上传的三个按钮里"上传文件"是主要按钮。文档表的单元格左右 6 像素、日期 12 像素，十列才放得进 64rem。控件边线取 `--muted` 与 `--line` 的 74%：再淡就不到 3:1。对话页的面板高度少了几像素，因为上下边距现在相等。

**顺带修好的**：侧栏的"新对话"与下拉伸出面板被切掉（没有 `box-sizing`）；深色主题里提示条与未读数是白字浅底，约 2:1；文档页的大纲套上了顶部导航的样式（选择器只写了 `nav`）；390 像素时每一页横向滚动 13 像素；文档表的操作格是 `display: flex`，边线断开。

**留下的**：`model.timeout: …` 这样的失败说明要等后端给结构化错误码；文件字段仍是 JSON 文本框；经地址直接打开"已连接的服务"时，窄屏的导航不会自己滚到当前项（要加逻辑）；手机上把文档表横向滚过去之后，标题会滚出视野。

**拿掉实验**：事项的标题拼进 `className` → 十二条字符串用例红；次要按钮的文字色掺到只剩 45% → 两套主题的对比度红；在改之前的代码上，恶意的 `priority`、`kind`、文档状态、连接状态四条用例红。逐个使用处把 `lookup` 换回直接取值或直接拼接（十四处），每一处都有用例红；提示条那一处从框架窗口的 `postMessage` 一路测到页面上的元素（八种恶意的级别）。

## 42. D68–D70：收件箱说人话、发起页能选文件、应用的通知有上限（第 13 批，2026-12-22；设计在平台仓库 `docs/adr/workspace-inbox-launcher-design.md`）

没有迁移，契约不变；回滚退回上一版即可。

| # | 决策 | 理由 |
|---|---|---|
| D68 | **收件箱把跟随器的话换成成员的话，跟随器写的格式不动。** `apps/web/src/runItem.ts` 只认 `producer` 为 `idp-workspace`、`ref` 为 host/run、标题带状态后缀的事项：状态取自后缀，正文取自摘要的固定句式（交付的文件清单、等待确认的工具名、失败的错误码与说明，后者交给 `runFailure`）；认不出的句式原样显示。除完成时的回答仍按 Markdown 渲染外，一律是文本节点。搜索同时找原文与生成的中文。**标题后缀与摘要格式是接口**（平台脚本、嵌入应用都读），不加字段；样例 `internal/runs/testdata/run_items.json` 由 Go 测试逐条比对（`UPDATE_RUN_ITEMS=1` 重写），前端测试读同一份，哪一边单独改都会红。旧的那句"不能在 Workspace 里确认"也在样例里，旧行不会改写。 | 同一个失败在对话里是中文，在收件箱里是英文和错误码；加列要迁移，换来的只是措辞 |
| D69 | **发起页的文件字段是选文件，不再是 JSON 文本框。** 判断哪些属性收文件的谓词 `takesFiles`（`src/files.ts`）与对话页共用，和服务端 `schema.FileFields` 的规则相同。控件在 `role="group"` 里而不在 `<label>` 里：点标签会触发里面第一个按钮，可能正好是"移除"。每个字段最多 `min(maxItems, 10)`，整个表单最多 10（服务端的上限）；同一时间只有一个字段在上传，合计才数得准；上传中不能发起；传不上的写在字段下面，不发送。移除只从列表去掉，不删除文件。单值发编号字符串，多值发数组。发起失败改用 `friendly()`，它补上 `QUOTA`。 | 成员不会手写文件编号 |
| D70 | **嵌入应用能占用成员多少注意力，由外壳限。** 每个应用 10 秒最多 3 条通知；页面上同时最多 4 条，同一应用最多 2 条，挤的时候先挤应用的，外壳自己的总能显示。要确认的动作同时只能问一次，成员拒绝后 10 秒内不再问。超过的调用得到 `RATE_LIMITED`，不弹框。计数在 `src/appLimits.ts`，按应用名，由 `App` 持有一份：重载框架、换主题、应用列表更新、离开再回来都不清零。`window.confirm` 会停住页面，那段时间里应用发来的消息在它关掉之后才送到，所以"正在问"到下一个宏任务才放开，否则排着的调用会一个接一个再弹。`notify` 的 `source` 只用来计数，不显示、不进属性。 | 第三方应用可以刷屏，或用确认框挡住整个页面 |

**跟随器的修正**（F1–F6，测试都先红过）：标题先缩基础部分再接后缀，后缀总是完整的，`validate()` 对标题与摘要按字符计数，与数据库的 `length()` 和契约一致（原来按字节，200 个汉字的动作标题连"运行中"都写不进去）；摘要按字符切，写入前去掉 NUL 与非法 UTF-8（原来 PostgreSQL 回 22021，条目停在"运行中"）；"结果不可用"的摘要不带错误原文，原文进日志；等待确认的那句改为说在对话里确认；成员决定之后、运行继续时条目回到"运行中"，只写一次。

**与设计不同的地方**：设计说恢复后读到第一个事件就写回"运行中"。idp-host 对有两个待确认调用的运行，决定第一个之后就发 `idp.host/confirmation.decided`，运行却还在等第二个，也不会再发一次中断；所以这个事件不算，等到下一个（`RUN_STARTED`）才写。第一个事件就是运行结束时不写，直接写结局。

**知道并接受的**：模型的回答自己以 `Files delivered: x` 加空行开头，会显示成一行"交付了文件：x"，没有下载入口。应用可以连续发起不需要确认的动作，这要在服务端限。动作在成员同意之后可以马上再问一次。`externalRef`、`ref.id`、处理结果与备注仍按字节计数，比契约严，没有改。

**体积**：主包 JS 基线 115209 → 117204，加的 1995 是本批的代码（117639 → 119634）；允许多 3 kB 不变，还剩 642 字节。主样式表 7695 → 7775。

**拿掉实验**：文件清单与说明改走 Markdown，或把文字放进 `className`；不看 `producer`，或不看 `ref`；搜索只找原文；把组换成 `<label>`；去掉字段上限、表单上限、上传中的两道拦截；单值也发数组；失败的上传不说；计数放回 `shellHandlers`；去掉通知上限、来源、外壳优先、同时一个、拒绝后的等待、推迟放开；Go 一侧后缀先接后切、按字节计数、保留 NUL、摘要带原因、每个事件都写、第一个决定就写。每一项都有用例红。

## 43. D71–D75：跟丢了的运行事项自己好（第 14 批，2026-12-22；设计在平台仓库 `docs/adr/workspace-run-item-recovery-design.md`）

跟随器只在内存里（D11）：Workspace 重启、idp-host 切断事件流、等待确认时令牌过期，事项就永远停在"运行中"、"等待确认"或"结果不可用"，票据不提前作废（D27），文件标记不写（D41）。现在成员在场时，Workspace 用他这次请求的凭据替他对一遍账。没有迁移，契约不变，不保存令牌，没有常驻的后台任务。

| # | 决策 | 理由 |
|---|---|---|
| D71 | **运行事项的状态只往前走。** 三档：未结束（运行中、等待确认、等待输入）＜ 结果不可用 ＜ 有结局（已完成、失败）。低一档的不写；已有结局的不再写（先到的为准，两边读的是同一条事件流）；"已不在 idp-host"不被"跟不上"替换；标题结尾不认识的（擦除后的 `[erased]`）不写；标题、摘要、到期时间都相同的不写。规则在 `internal/runs`（`forward`），经 `postgres.ItemInput.Allow`（只有进程内能设，`json:"-"`）在 `PutItem` 锁住那一行之后被问到；说不写时返回已存的事项，版本号、更新时间、事件流都不动。跟随器的每次写入都带它。**对账写未结束的状态时另有一条规则**（`unchangedSince`）：已存的版本号仍是它读到的那个才写，否则会把活着的跟随器刚写的"运行中"盖回"等待确认"；凭这个条件，"结果不可用"可以改回"等待确认"。到期时间按微秒比较：idp-host 的时刻精确到纳秒，列只存到微秒 | 对账与活着的跟随器可能在两个副本里同时写同一条；不需要租约，只要谁都不能把它写差 |
| D72 | **候选是一个查询，运行号与会话号取自调用记录。** `StuckRuns`：成员自己的（只指派给他一个人）、本工作空间、生产者是 `idp-workspace`、打开着、30 天内有变化、标题以未结束的三种或"结果不可用"结尾且不是"已不在"，并且在 `action_invocations` 里有他本人从这个工作空间发起、成功的那次 `host.run`（同 `InvocationByResult`，条件里带着索引 `action_invocations_host_run` 的谓词）。新的在前，最多 20 条 | idp-host 不一定再查归属（`static` 凭据、管理员），所以只问成员自己发起的；事项里的字不进地址 |
| D73 | **对账一条（`Follower.Recover`）与何时对账。** 先读 `GET /v1/runs/{id}`（10 秒）。在跑：事项说在等的改回"运行中"。在等成员：读事件到当前这次中断，写"等待确认"；每次中断之后先读一页不带 SSE 的 `/events`，因为最后一次中断之后事件流会一直开着。已结束满 30 秒（`finishedAt`，留给活着的跟随器先写）：从头重放（20 秒，idp-host 在每次中断处关流，接着上次的事件号再读），中途不写，读到结局才走与 `Follow` 共用的收尾 `finish`：作废票据、写结局、文件标记整体写一次；中途断了什么都不写。idp-host 用自己的错误格式答 404 `NOT_FOUND`：写"结果不可用"，摘要是固定的 `The run is no longer on idp-host.`，不再是候选；别的 404 不算。401、408、429、5xx、网络错误说的是凭据或 idp-host，这一轮到此为止；其余失败是这次运行自己的，5 分钟内不再试。**触发**：读收件箱之后；收件箱的事件流连上时与连着期间。两处只是请求一轮，在请求之外的协程里做，不用请求的 context；有候选才去取凭据。每个（租户、工作空间、成员）同时一轮、两轮相隔 60 秒，每副本同时 4 轮，一轮最多读 5 次运行的事件 | 成员在场时凭据就在手里；不在场，事项不变，也没有人看 |
| D74 | **生产者的三个接口拒绝主体名 `idp-workspace`**（创建、列出自己生产的、结束），403 `FORBIDDEN`，管理员也一样。它不是保留的主体名：成员接口不受影响，四个组件共用的 `ValidSubject` 没有改 | 生产者的名字就是主体名。叫这个名字的生产者原来能列出所有成员的运行事项，能撤回它们，还能预先放一条等对账来写 |
| D75 | **收件箱的事件流在令牌过期的时刻结束。** 令牌只在连上时验一次，原来过期或已登出的令牌能一直收下去。页面本来就会带着当前的令牌从上次的位置重连；现在另外：曾经连上过的流，同一个令牌被拒 5 次（约 10 秒）之内继续试，因为睡眠过的页面可能先重连、后刷新令牌；成员退出时流一并停止，重新登录后重新开始。成员看不到任何提示 | 一个凭据的权限不该比它自己活得久；对账也总是拿到有效的凭据 |

**与设计不同的地方**：(1) 设计 3.1 说低一档的不写，3.3 又要把"结果不可用"改回"等待确认"；取后者，但只在版本号没变时。(2) 设计让事件流每 60 秒请求一轮；轮与轮之间从上一轮结束算 60 秒，同样间隔的计时器会隔一次落空，变成两分钟，所以事件流每 15 秒请求一次（`RecoverAsk`），是否开始仍由计数决定。(3) 一页里有 `RUN_STARTED` 而没有结束，说明成员刚刚决定、运行继续了：不再开流去等（会撞上时限，罚一个健康的运行），什么都不写，下一轮再看。(4) 只在宽限期内被接受的过期令牌不请求对账。(5) 设计以为 `PutItem` 的行锁带着标记表的连接；它锁的那条语句没有连接，没有改，锁住之后再读整行。

**修不到的**：没有调用记录的运行事项（进程死在启动跟随与写记录之间、写记录失败、同一幂等键的并发请求输了），转发接口对它们本来也答 404；30 天以前的；成员不在场时的。事项说"结果不可用"而运行还在跑时不改，等它结束或等成员。对话的事件流（`…/runs/{run}/events`）当时只在连上时验令牌；D77 之后它也在令牌过期时结束。

**升级与回滚**：升级后成员打开收件箱，以前卡住的事项在一两分钟内变成结局并排到前面，已读与归档不变。滚动升级期间旧副本的写入还不守 D71。自己写的收件箱事件流客户端要会重连。回滚退回上一版即可。

**红与拿掉实验**：保留名、事件流在过期时结束、页面等新令牌与退出后停流，这几条测试先在改之前的代码上红过；其余的测试与实现一起写，再逐个拿掉防护看它红：两种时限、请求之外的协程、每成员的间隔与键、补读的名额、5 分钟再试、idp-host 的故障不记在运行头上、跟随器写入的规则、存储层不问规则、行锁、微秒比较、`finishedAt`、与调用记录的连接（整个、成员、工作空间）、别的 404、补读出错也收尾、只读一段、标记先写、不认识的结尾、墓碑、版本号、不带 SSE 的那一页、`RUN_STARTED` 的区分、改回"结果不可用"、过期结束、过期令牌、三处触发、凭据只在需要时取、三个接口各自的保留名。每一项都有用例红。假 idp-host 在 `internal/runs/runstest`（在每个 `RUN_FINISHED` 处关流，没有更多事件时流一直开着，也答不带 SSE 的一页）。

**体积**：主包 JS 基线 117204 → 117294，加的 90 是页面重连的代码（119634 → 119724）；允许多 3 kB 不变，还剩 642 字节。

## 44. D76–D79：网络出问题时，页面仍然是对的（第 15 批，2026-12-22；设计在平台仓库 `docs/adr/workspace-conversation-hardening-design.md`）

网络抖一下，对话里的这一轮就"失败"，按"重试"会把问题重发一遍；赶上令牌刷新还会被登出。另外，运行的事件流经 Workspace 转发时从来没有逐条刷出过：响应写入器被追踪中间件包着，`w.(http.Flusher)` 断言失败，事件攒够 4 KB 才发（试用环境实测，9889 字节分 3 次到达），所以回答一大块一大块地跳。没有迁移，契约不变，没有新依赖。

| # | 决策 | 理由 |
|---|---|---|
| D76 | **连接出了什么事，不等于运行出了什么事。** 页面读运行事件只有一个位置：这一轮的 `lastEventId`，事件读懂了才前移，每次重连都从它开始。见到结局之后，连接上的任何错误都不理。中断之后不再等成员在这个页面上决定，立刻接着读：那条流一直开着，在别处决定的、过期的都会自己到。干净地结束而有新事件，立刻接着读；其余（抛错、401、5xx、干净地结束而没有新事件、45 秒没有任何字节）等 1.5 秒起翻倍、30 秒封顶再读。来了新事件，或一次连接持续送来字节 60 秒以上，计数清零；连续 8 次没有进展，这一轮标上 `lost`：状态不变（还是运行中或等待决定），所以"停止"、输入框照旧，文字是"和服务器的连接断了，运行可能还在继续。"（最后一次是 401 时说"登录已失效，请重新登录"），按钮"重新连接"只读事件。停止、决定也会立刻重连。403、404 与其他重试无用的 4xx 立刻失败，说成员的话；410 与流里的 `RUN_ERROR ERASED` 走"这个会话已删除" | "重试"会重发问题，而原来那次运行还在跑，idp-host 会答 409；一次运行可能几十分钟没有事件，每次令牌到期都是一次干净的结束，不能算作断线 |
| D77 | **转发按字节照抄，每次读到就刷出**（`http.NewResponseController`，它会穿过中间件），没有行长限制，也不再改行尾。在令牌过期的时刻静静结束，上游请求随之取消；连上之前就已过期（在校验的宽限之内）答 401。每次写之前设 60 秒的写超时，代替原来的"不限"：取消上下文解不开一个卡在慢客户端上的写。上游中途断开：客户端拿到断点之前的原样字节，响应就此结束，日志记运行号与断开的种类。没有凭据、地址不对时，调用方读到固定的一句 `the workspace could not reach idp-host`，原因进日志 | 页面的看门狗要靠保活到得了页面才成立；一个凭据的权限不该比它自己活得久（D75 只管了收件箱那条流）；原来断开时会把半行当成一行发出去 |
| D78 | **只有登录服务明确拒绝才登出**：4xx 且带 OAuth 错误码（`invalid_grant` 之类），429 除外。网络错误、5xx、发现文档读不到、不是登录服务自己的 4xx，按 D76 的退避一直重试。睡眠后重新载入的页面，令牌在本地看已过期而手里有刷新令牌，这时的 401 也不登出，等刷新的结果。成员退出之后才到的刷新结果不算。令牌变了就重启收件箱的事件流，从原来的位置接着读，列表不清空 | 网络闪断恰好赶上刷新，就把成员登出、对话页整个卸掉；事件流对同一个令牌被拒几次就放弃，新令牌来了也没有人再叫它 |
| D79 | **收件箱的事件流重新连上之后重读一次列表**，两次重读至少隔 30 秒，间隔之内的请求推迟而不丢掉。首次连接比列表晚 5 秒以上（服务端只补最近 5 秒）、列表第一次没读到时也重读。合并：重读期间经事件流或成员自己的标记到来的条目，除非列表里的版本更高，都以它为准；已知条目保持现在的顺序；新条目插在列表里它的邻居旁边；不在列表里的去掉。首次读取用同一套合并。这条流也有 45 秒的看门狗 | 已读、归档不改版本号，事件流不会送来；整个替换会把重读期间做的标记改回去，按列表重排会让一行在成员按"同意"的时候挪走 |

**与设计不同或设计没说的地方**：(1) "连续 8 次"是第 8 次没有进展时就标上，中间等 7 次，共 1 分 46 秒，不是"两分多钟"。(2) 设计只列了 403、404；其余 4xx（401、408、429 除外）也立刻失败，重试不会变好。(3) 设计没有提 `workspaces` 的 401 也会登出，见 D78。(4) 设计说 30 秒内只重读一次，没说间隔之内又断的怎么办；丢掉会漏掉变化，所以推迟到间隔结束。(5) 一条完整但不是 JSON 的事件：位置不因它前移，后面的好事件照常读；它若是连接里的最后一条，重连会再读到它。

**知道并接受的**：刷新的答复在路上丢了，而登录服务轮换刷新令牌并且不许重用，重试会被拒绝，成员要重新登录。"连接断了"之后网络恢复，要成员按一下。每次令牌刷新后收件箱重读一次列表。

**升级与回滚**：Workspace 前面的反向代理不能缓冲 `text/event-stream`，否则保活到不了页面，页面每 45 秒重连一次。回滚退回上一版即可。

**红与拿掉实验**：D76–D79 的测试先在改之前的代码上红过，只有"安静的运行不耗预算"与"`invalid_grant` 时登出"两条在旧代码上本来就绿。转发的测试经过 `HTTPMiddleware`、用真实 HTTP（`tests/integration/relay_test.go`）；到期与断开两条在旧代码上先被"不刷出"挡住，所以又在只补上刷出的旧代码上红了一次。之后逐个拿掉 35 处防护，每一项都有用例红：刷出（整个去掉，或改回断言）、到期、写超时、断开的日志、固定的句子；位置（解析前前移、不从这一轮取）、结局之后的规则、`lost` 换成失败、计数的两种清零、立刻失败、两种已删除、看门狗、中断后等决定、停止与决定之后重连；网络错误就登出、任何 4xx 都算拒绝、退出后才到的刷新、睡眠后的 401、令牌变了不重启流、重启不带位置；不重读、没有间隔、间隔内的请求丢掉、首次连接晚、首次读取失败、合并的五条规则。

**体积**：主包 JS 基线 117294 → 118555，加的 1261 是本批的代码（119724 → 120985）；允许多 3 kB 不变，还剩 642 字节。主样式表没有变。

## 45. D80–D83：错误信息里不带内部的东西，外加三个小项（第 16 批，2026-12-22；设计在平台仓库 `docs/adr/workspace-error-text-design.md` 第二版，第 4 节优先）

调用 idp-host 失败时，错误信息带着它的内部地址，存进调用记录，又经桥原样交给发起调用的第三方应用；读凭据文件失败时，文件路径也这样交了出去。没有迁移，契约不变，没有新依赖；回滚退回上一版即可。

| # | 决策 | 理由 |
|---|---|---|
| D80 | **调用方读到的是哪个系统、答了什么，不是它在哪里。** `dispatch.Downstream.Name` 在 `main.go` 装配四个下游时填上（`idp-host`、`idp-cmi`、`idp-mcp-bridge`、`idp-eer`；空着时说 `the target system`），信息成为 `idp-host answered 403 FORBIDDEN`、`idp-host unreachable`、`no credential for idp-host: …`、`the workspace could not reach idp-host`。状态码与目标的错误码一字不动（页面的 `friendly` 靠它们）；令牌端点的 OAuth 错误码也保留。凭据文件的错误在源头改（`config.go`）：对外只说 `the credential could not be read`。**原因去日志**：`transport.Hide` 是有两段文字的错误，`transport.Cause` 取出全部；`Failure.Cause` 与 `Problem.Cause` 带着它，API 层记一行，没有令牌，没有请求体。webhook 不变：那是应用自己的地址，信息里本来就没有。<br>**清洗**（`workspace.NoAddress`，前端 `withoutAddresses`）是第二道，只用在错误的文字上：存储层扫描调用记录的那一处（成员读、管理员读、幂等重放都经过它；库里的旧行不改）；擦除各域的失败原因（写入时与读出时）；跟随器写 ` — failed` 的摘要时，只洗 idp-host 的那句话，不洗交付文件的名字；桥交给应用的错误，以及它自己没有好结局的运行的摘要。**回答不洗**：完成的运行的摘要是智能体的 Markdown，链接与换行都要留着 | 第三方应用不该知道平台内部的布局；运维仍要能查到 |
| D81 | **`QUOTA_EXCEEDED` 有自己的说法**："现在任务太多，或今天的用量已经用完，请稍后再试"，发起页与对话页都经 `friendly`。只认这个错误码，不认裸的 429 | idp-host 的并发上限与当日用量是同一个码，两种情况都该稍后再试；应用的后端答 429 有它自己的原因 |
| D82 | **对账里的一条坏运行不再挡住后面的。** 某个运行的请求得到 5xx 或没有答复时记一次警告，这一轮照旧到此为止；有警告的运行再次这样失败，就放到一边（5 分钟），**这一轮继续**。警告在这个运行被读到时撤销，一小时没有再见到也撤销。401、408、429 说的是凭据或限额，不记警告，每次都结束这一轮。于是前面有 n 条坏的，后面的在第 n+1 轮补上；idp-host 停机十分钟再恢复，五轮之内全部补上 | 分不清是 idp-host 的故障还是这个运行的，一次不够下结论，两次就不该再让别人等 |
| D83 | **长度一律按字符算**：`externalRef`、`ref.id`、处理结果与备注、实体编号、工作上下文的会话号、工作空间显示名、成员主体名、撤销与擦除的原因、应用标题与发布者。只放宽，原来能过的仍能过；报错不再回显实体编号 | 契约的 `maxLength` 与列的 CHECK 本来就按字符 |

**什么算地址**：`协议://` 加可打印的 ASCII，到 `)`、引号、反引号或 `>` 为止；带端口的 IPv4；带方括号与端口的 IPv6；`主机:端口`，主机要有字母，要有点或连字符，没有下划线，端口 2 到 5 位。规则里不用 `\s`，Go 与 JS 对全角空格的看法不同。Go 与前端的测试读同一份 `internal/workspace/testdata/addresses.json`；另用 20 万条随机拼接的文字比过两边，没有不同。前端原来的 `noAddress`（还把空白压成一个空格）留给页面自己的提示用，换成了同一条规则；桥用不压空白的 `withoutAddresses`。

**比设计多做的**：时间戳 `2026-12-22T10:20` 合乎"主机:端口"的字面规则，单独排除；令牌端点地址写错时的错误（`exchange.go`）也带地址，一并改了；目标的错误码若本身是一个地址，也洗；桥把 ` — result unavailable` 的摘要也洗（D68 之前写下的带着原因），那也不是回答；早先存下的擦除原因在读出时洗。

**知道并接受的**：没有点也没有连字符的 `主机:端口`（`localhost:8450`、`postgres:5432`）不洗，它和 `order:1001` 分不开；不带端口的主机名与 IP 不洗。`store.go:88`、`order-no:1001` 这样的错误文字会被当成地址洗掉。状态请求得到 200 却不是 idp-host 的答复时（登录页之类），这一轮照旧结束，也不记警告。idp-host 不答复而警告又积累了很多时，一轮要逐个等满时限（最多 20 条，每条 10 秒），占着每副本 4 轮中的一个。运行事件的转发（`relayStream`）归第 15 批。

**体积**：主包 JS 119724 → 120031（+307），基线 117294 不变，还剩 335 字节；样式表不变。

**拿掉实验**：名字换回地址（两处）；目标的错误码不洗；凭据文件的错误原样；请求构造的错误原样；两处日志；调用记录、擦除原因读出时不洗；`safeError` 留着地址；失败的摘要不洗；回答也洗；有警告也结束这一轮；第一次就放到一边；401、429 也记警告；没有答复不记警告；警告不撤销、不过期；时间戳不排除；桥的错误、桥的摘要不洗；桥也洗回答、也压空白；不认 `QUOTA_EXCEEDED`；认裸的 429；十二处长度逐个改回字节。每一项都有用例红。

## 46. D84–D85：回答还在写的时候就有引用标记，每个增量只重画变了的那一块（第 18 批，2026-12-22；设计在平台仓库 `docs/adr/workspace-streaming-citations-design.md` 第二版，第 4 节优先）

回答里的 `[n]` 一直是纯文字，到运行结束才一次变成标记（D34-9）。而 idp-host 在运行中就知道编号对应哪条来源，`GET …/runs/{id}` 不看状态、总是带着它们，页面只是没有去读。另外，每来一个增量，整个对话里每一轮的 Markdown 都重新解析一遍。只动前端：没有迁移，契约不变，没有新依赖；回滚退回上一版即可。

| # | 决策 | 理由 |
|---|---|---|
| D84 | **"没有核对过"只有一种表示：`evidence.provisional`。** 三处都用它：运行中读到的来源；历史里没有完成的运行（`evidenceOf`）；收到 `RUN_ERROR` 时手里的来源，即使 `run.sources` 先到了。它只有来源，没有结论：`cited`、未核实、未列出一律去掉（`unchecked`）。<br>**显示**：列表里有的编号是标记，名字是 `[n] 标题`；没有的保持原来的文字，一组里一个都没有时整组原样（`[7, 8]` 不变成 `[7][8]`）；列表的标题是"来源（n）· 尚未核对"，没有徽标与提示，一直折着。`run.sources` 到了就整个换掉，它是空的也换。<br>**读**（`sourcesReader.ts`）：工具结果、`numbered > 0` 的 `context.resolved` 与 `context.stale` 之后 300 毫秒读一次；同时只有一个，在途时又有编号就回来之后再读；失败不提示，按 D76 的退避重试，连续 8 次为止，下一个触发或成员按"重新连接"时重新开始。`run.sources`、结局、切换对话都停掉读取并丢弃晚到的答复；`RUN_ERROR` 时立刻读最后一次，代替在途的那次。刷新页面时，线程的运行列表里已有的来源直接用上。<br>**写**：闭包里的轮次与页面上的轮次各写一次，不整个替换，页面上还有成员刚做的决定与"连接断了"。`decide` 按运行号找轮次，不再按对象是否同一个 | 成员读回答的时候就想知道依据；但核对在运行完成时才做，在那之前说"请核对"或"没有引用"都可能是错的。失败、取消的运行从来没有核对过，以前刷新之后却显示成核对过的 |
| D85 | **`Markdown` 与 `RunSources` 用 `React.memo`**，别的不做 | 它们的属性在没有变化时是同一个对象；块与轮次的视图每次都收到新的回调，记忆化没有用 |

**与设计不同或设计没说的地方**：(1) `decide` 只按运行号找还不够：以前对象换了就不写，恰好挡住了"决定的答复比运行的结局晚到"；现在还要求这个调用仍在等，否则已经结束的一轮会变回"运行中"。(2) 历史里不只是 FAILED 与 CANCELED，凡不是 COMPLETED 的都算没有核对。(3) 重试有上限，与跟丢运行的次数一样；设计没说。(4) 最后一次读取在收到 `RUN_ERROR` 的那一刻发出，不等连接关上；它失败了不再试。(5) 写页面的函数现在都核对运行号，不只是这条路。

**知道并接受的**：重放一次进行中的运行，会为重放的那些事件读一次。结束时引用过的来源排到前面，列表的顺序会变。最后一次读取还没回来成员就按了"重试"，那一轮的来源要刷新页面才看得到。运行完成而 idp-host 没有发 `run.sources`（有来源时它总会发），这一轮会一直写着"尚未核对"。

**红与拿掉实验**：`apps/web/test/streamingCitations.test.tsx` 27 个用例，在改之前的代码上红 25 个；另外两个（决定的答复晚于结局、晚于工具结果）防的是改 `decide` 带来的新问题，旧代码上本来就绿。之后逐个拿掉 31 处，每一处都有用例红：未列出的编号给结论、整组改写；不写闭包、不写页面、用 `show()` 写；`decide` 按对象找、不看是否还在等；答复回来不查中止、不跟随切换对话的中止、`run.sources` 之后不停；没有最后一次读取、最后一次不代替在途的；没有去抖、不限一个在途、在途时的触发丢掉；不重试、不设上限、重连后不补；任何上下文事件都触发；刷新页面不用已有的来源；历史、`RUN_ERROR`、读取各自留下结论，空的 `run.sources` 留下暂定的；徽标、标题、展开；两处记忆化，以及只比较文字的记忆化。第一遍有两处没有用例红（`decide` 不看是否还在等、读取恰好带回结论），补了用例。没有在真实浏览器里看。

**体积**：主包 JS 121288 → 121946（+658），基线 118858 → 119516，允许多 3 kB 不变，还剩 642 字节；样式表不变。

## 47. D86：审批这一个操作，按 idp-eer 自己的 schema 校验（第 19 批，2026-12-22；设计在平台仓库 `docs/adr/eer-contract-registration-design.md` 第 5 节）

`eer.decision` 调的 `POST /v1/executions/{id}/approval` 是 idp-eer 自己的接口（eer/v1），没有在 idp-contracts 登记；以前只有平台的 PATH B 在真实环境里验证它。只改测试，没有运行时改动，没有新依赖，镜像内容不变。

| # | 决策 | 理由 |
|---|---|---|
| D86 | **钉住用到的这一个操作，不登记整个 eer/v1。** idp-eer 的三个 schema（`tenant-id`、`execution-approval-request`、`execution-approval-ack`）逐字节拷到 `internal/dispatch/testdata/eer-v1/`。`TestEERDecisionContract` 把 `dispatch` 实际发出的字节（批准与拒绝各一次）按请求的 schema 校验，把假 idp-eer 的回答按回执的 schema 校验，并断言发出的每个字段都在请求里、读的两个字段（`decision`、`accepted`）在回执里必填。三个文件按各自的 `$id` 注册，`$ref` 在本地解析，不上网。拷贝与原件是否相同由平台的 `tools/platform.py check`（`GOLDEN_PAIRS`）比，这里不比 | 只有一个消费方、只调一个操作；登记要先给 idp-eer 写真正的一致性测试，还要带上三十多个没人用的对象。idp-eer 改了这三个文件，平台的检查就红，与登记之后变红是同一个时刻。`internal/schema.Compile` 不接受外部引用，所以测试直接用已有的 `jsonschema/v6` |

**放弃的**：公开的版本号、跨版本的兼容性检查、eer/v1 的其余对象。有了第二个消费方再登记。出错时读的 `error.code` 不在这两个 schema 里，仍只由 `TestEERDecision` 守着。

**idp-eer 改了 schema 时**：把三个文件重新逐字节拷过来，跑 `go test ./internal/dispatch`，红了就改 `eerDecision`。

**拿掉实验**：请求里去掉 `actor_id`，批准与拒绝两个用例都红（`missing property 'actor_id'`）。

## 48. D87–D90：等 idp-host 创建运行，以及没有等到时（第 21 批，2026-12-22；设计在平台仓库 `docs/adr/host-rewrite-latency-design.md` 第 4 节；idp-host 一侧是它的 D328–D330）

创建运行的请求里，idp-host 要换令牌、读工具目录、可能还调一次模型改写问题、向 idp-cmi 解析，合计可以超过 Workspace 原来的 10 秒。超时之后页面说"目标系统暂时不可用"，而运行可能已经建好：成员看不到它，也停不了它，它占着并发的名额。

| # | 决策 | 理由 |
|---|---|---|
| D87 | **创建运行的那一次 POST 有自己的时限，`targets.host.createTimeout`，缺省 30 秒，至多 40 秒；所有下游的连接 5 秒打不开就放弃。** 键在 host 自己的类型上，`eer`、`cmi`、`connections` 写了它启动失败。其余对 idp-host 的请求仍用 `timeout` | idp-host 把对外的调用限在 20 秒，再加至多 5 秒的排队；本服务的写超时是 60 秒，要给之前的换令牌（10 秒）和之后的询问（5 秒）留出来，所以有上限。原来没有拨号超时，包被丢弃的地址会等满整个时限 |
| D88 | **没有得到回答的创建，去问那个运行在不在。** 请求头已经写到连接上之后没有回答、回答读不懂、或得到 5xx：用同一个凭据 `GET /v1/runs/{运行号}`，运行号由调用号决定，不用猜。200 就按成功处理，运行号、会话号、状态取自它；404 隔 1 秒再问一次（提交可能正在进行）；还是没有，原来的失败不变。两次合计至多 5 秒，不随请求取消。没有凭据、连接没打开时不问；4xx 是回答，不问 | 重发 POST 不行：新会话不查重放，得到的是"运行已存在"的冲突 |
| D89 | **目标系统动作之后要留下的东西，不靠页面还在等。** 写收件箱条目、开始跟随、记调用，用不随请求取消的上下文，至多 10 秒；三种目标都是。动作失败时照旧用请求的上下文 | 浏览器在 idp-host 回答之后离开，条目与调用记录以前都会丢。失败的不改：一个因为浏览器离开而中断的请求若记成失败，同一个 `Idempotency-Key` 重试就只会得到那次失败 |
| D90 | **"上一次运行还没有结束"有自己的说法**："这条对话里上一次运行还没有结束，请等它结束或先停止它"。idp-host 对它与"会话属于另一个智能体"用同一个 `CONFLICT`，只有文字不同，而 D80 之后 Workspace 只转述状态码与错误码。现在 `dispatch` 把 idp-host 的文字与已知的那一句**整句比对**，相同才在信息后面加上这一句（`idp-host answered 409 CONFLICT: a run is still in progress on this thread`）；idp-host 的文字本身仍然从不转述 | 超时之后在同一个会话上重试，得到的就是它，以前被说成"可能属于另一个智能体" |

**知道并接受的**：idp-host 自己答的 5xx（例如 `onError: fail` 的 502）也会问两次，失败晚 1 秒多到。没有任何回答时最长约 45 秒（换令牌 10 秒、创建 30 秒、询问 5 秒）。idp-host 改了那句话，页面就退回原来的说法。两次询问之后才提交的运行仍会成为没人跟的运行。

**拿掉实验**：不去询问，`TestARunTheHostDidMakeIsAdopted` 全部红（集成测试 `TestARunMadeWithoutAnAnswerIsTheMembers` 在实现之前是红的）；不问第二次，"a moment later" 与 "the failure stands after a second question" 红；询问随请求取消，"browser left" 红；没发出去也问，"never sent" 红；其余请求也用创建的时限，"the other calls keep theirs" 红；创建用普通的时限，"an answer later…" 红；跟随或记调用用请求的上下文，`TestABrowserThatLeavesDoesNotLoseARunThatWasStarted` 红；去掉拨号超时，`TestADroppedConnectionIsGivenUpAtTheDialTimeout` 红（12 秒）。

## 49. D91–D95：契约里写的上限在写入时都执行，转述的拒绝不带地址与令牌（第 22 批，2026-12-22；设计在平台仓库 `docs/adr/workspace-finishing-design.md` 第二版，第 6 节优先）

契约给生产方、管理员与成员写的东西都写了上限，手写的校验漏了一部分：超过的值原样入库，读出来的对象反而不符合契约；有几种由 PostgreSQL 拒绝，答的是 500。没有迁移，没有新依赖；页面只放宽了错误代码的一处形状（D95）。

| # | 决策 | 理由 |
|---|---|---|
| D91 | **契约是裁判：契约拒绝的，写入时就拒绝，状态码与错误码同旁边的检查。** 补上的：收件箱条目的 `ref.kind`、`ref.url`、动作的 `label`、每个 assignee（1 到 256 个字符）、动作的 `input: null`；清单的 `description`、动作的 `title` 与 `description`、动作至多 50 个、角色至多 20 个且不重复、两处 `url` 的长度与形状（路径里的空格、结尾单独的 `#`、大写的协议名以前能过）、`version` 的长度（以前撞上列的 CHECK，答 500）；关闭条目时 `outcome` 的上限对每一种方式都查。<br>**由契约推出来的测试**（`tests/integration/contract_limits_test.go`）守住它：手写的只有路由写哪些字段、哪些定义没有人写、每个 `pattern` 的样例、故意不同之处；每个长度、个数、枚举的用例从 `schema.json` 生成，先给契约自己判，再发给真实的 API；接受了的，答复还要符合契约。契约多出一个字段、一个定义、一个没有样例的 `pattern`、一种没见过的限制，测试就红。处理函数里不直接用契约校验请求体：`required` 说的是存下来的对象，会拒绝现在合法的请求<br>**故意不同之处**只有四类：大写的 `itemId` 存成小写；清单里缺失的列表、以及任何为 null 的列表是空列表，存成 `[]`；撤回时空的 `outcome` 存成 `withdrawn`；可选的 `app`、`itemId`、`priority` 给空字符串等于没给（发出零值的生产方不能因此卡住） | 一处上限只写在契约里等于没有；靠人记着两边一起改，已经漏了十几处。idp-eer 撤回时发的正是 `outcome: ""`，拒绝它，它的投影器会停在那一条上永远重试；空着存下，条目又不符合契约。空字符串是 Go 的生产方不写 `omitempty` 时的样子，与 idp-eer 的情形相同 |
| D92 | **要入库的文字里有 NUL，答 422。** 条目、清单、工作上下文、安装的配置按写成 JSON 之后的整体查一次，里面的 Schema 与预置输入也在内；显示名、成员名、撤销原因、关闭时的三段文字各自查。预置输入与安装配置重新写一遍再存：半个代理对与不是 UTF-8 的字节变成 U+FFFD，与别的文字一样。**调用记录的失败信息**在记录的地方截到 2000 个字符并去掉 NUL：`eer.decision` 把成员给的 `executionId` 原样带在里面。<br>**目标系统的回答**在记录时不能再拒绝：动作已经做了，答 500 会让人再做一次。里面的 NUL、半个代理对、不是 UTF-8 的字节换成 U+FFFD，数字原样；调用方第一次与重放得到的都是存下的这一份。<br>**只用来查找的值**（路径、过滤条件、要安装的版本号）在 `InTenant` 一处处理：PostgreSQL 说参数不是文字（22021）时答 422 `INVALID`。不在解码路径与查询时一律拒绝，因为文件名与撤回理由是清洗后照收的 | PostgreSQL 的 `text` 与 `jsonb` 都不收 NUL，以前答 500，像是服务坏了 |
| D93 | **下游的错误代码**符合 `^[A-Za-z0-9_.-]{1,64}$` 才转述，否则是 `HTTP_<状态码>`；调用动作、`systemProblem`、界面刷新用同一个函数（`workspace.RelayedCode`）。原来的代码在日志里，至多 200 个字符 | 设计第一版的"大写开头"会抹掉 idp-eer 的全部代码（`access_denied`、`principal_actor_mismatch`、`approval_state_conflict`） |
| D94 | **转述下游 4xx 的信息用严格档**（`workspace.Relayed`，`internal/workspace/relayed.go`）：只删不会认错的。`协议://…` 不分大小写，**`kb://` 除外**（它是 idp-cmi 里文档的名字；它后面若还有地址，照删）；带端口的 IPv4、带方括号与端口的 IPv6；`localhost:端口`；带点的主机名加端口；以 `eyJ` 开头的 JWT；`Bearer` 后面 20 个字符以上的一串。顺序是先去掉看不见的字符，再清洗，最后截到 500：零宽字符后面能藏一个地址，截断能留下半个。地址换成"（地址已隐去）"（与以前相同），令牌换成"（凭据已隐去）"。只在 Go 里有：页面对它显示的信息照旧用 D80 的通用规则 | 4xx 的信息是写给调用方看的，里面有标识符；通用规则会删掉 `office-assistant:10`。以前只删小写的 `http(s)://` |
| D95 | **契约 1.9.0**：`Problem.code` 放宽成 `^[A-Za-z0-9_.-]{1,64}$`，失败的 `Invocation` 的示例改成 `idp-host unreachable`，`MemberFile.name` 的说明写明名字截到 200 个 UTF-8 字节。对象与字段不变。桥的 SDK（`packages/bridge`）与"已连接的服务"页各有一份代码的形状，一并放宽；SDK 的测试读契约里的 `pattern` | 服务自己就发 `surface.set_invalid`，契约却不许；SDK 把带点的代码当成不合规的消息丢掉，应用只能等到超时；示例还是 D80 之前的说法 |

**知道并接受的**：严格档分不清带点的标识符加冒号加两位以上的数字（`doc.2:10`、`store.go:88`）与主机名，照删；单标签的 `postgres:5432` 与 `order:1001` 分不清，不删；带下划线的不算主机名。页面显示这些信息时仍过通用规则，`office-assistant:10` 在页面上还是会被删，D80 以来就是这样。已经入库的不改：以前空着存下的 `outcome` 读出来仍是空的，超长的清单已安装的照常可用。应用后端的回答里若有 `jsonb` 装不下的数字（如 `1e200000`），记录仍写不进去，答 500，与以前相同。

**升级与回滚**：重新登记一个超过上限的清单（同名同版本也算）会答 422，已经发布和安装的不受影响；生产方发超限的条目会答 422，升级前先看它们发什么（平台与 idp-eer 发的都在上限之内）。按旧形状校验 `Problem.code` 的消费方要放宽。回滚退回上一版即可。

**红与拿掉实验**：五条集成测试、代码与严格档的测试都先在改之前的代码上红过。逐个拿掉：`ref.kind`；`input` 的 null；空的 `outcome` 原样存、或拒绝；条目与清单的 NUL；`description` 按字节数；`url` 的形状；角色重复；`version` 的长度；`itemId` 不转小写；信息不截；`kb://` 不例外；先清洗后去零宽字符；先截断后清洗；代码不退回、只认大写；回答里的 NUL 不换、不重新写一遍；22021 不转成 422（两处 `InTenant` 各自）。给契约临时加上 `capabilities` 的 `maxItems`、`publisher` 的 `pattern`、`summary` 的 `contentEncoding`、条目的新字段、动作的带上限的新字段、一个新定义。每一项都有用例红。

## 50. D96：链路追踪里只有路由的模板，没有路径（第 24 批，2026-12-22）

追踪的中间件先用"方法 + 原始路径"给 span 起名，等路由匹配之后再换成模板；而认证中间件交给路由的是请求的一份拷贝，模板记在拷贝上，外面读不到。所以 `/api/`、`/v1/` 下所有要登录的路由，span 名一直是原始路径：配置了 OTLP 端点时，`DELETE /api/v1/workspaces/{ws}/members/{subject}` 把成员的主体号送进了追踪系统。没有迁移，没有新依赖，接口不变。

| # | 决策 | 理由 |
|---|---|---|
| D96 | **span 的名字与属性只带路由的模板，从不带路径。** span 一开始就叫 `<方法> (unmatched)`，匹配到路由后改成模板（处理函数 panic 时也改）；认证中间件在处理之后把拷贝上的 `Pattern` 写回原请求，与 idp-cmi 的 D98 同一做法。属性仍只有方法与状态码。没到路由的请求（没有令牌的 401、只收擦除凭据的 403、405、没有这个路由）保留 `<方法> (unmatched)`（**D97 起**：401 与那个 403 改用它们所请求的路由的模板）；壳的页面与静态文件、以及没有对应路由的 GET，都是 `GET /` | 路径里有成员、文件、会话、运行的标识；主体擦除（D37）清不到追踪系统里的数据，所以不能让标识进去。认证是追踪与路由之间唯一交出拷贝的一层，写回一行就够，不必像 idp-host 那样在上下文里放一个容器；以后再加这样的一层而忘了写回，名字只会退回 `(unmatched)`，不会漏出路径，`TestEveryRoutesSpanIsNamedAfterItsPattern` 也会红 |

**知道并接受的**：以前已经导出的 span 不会改，要靠追踪系统自己的保留期或在那里删除。按原始路径写的追踪查询要改成按模板。日志不在这一条里：请求失败与下游失败的两条日志（`writeError`）当时仍带路径，**D104 起**也只有路由的模板。

**红**：`TestEveryRoutesSpanIsNamedAfterItsPattern`（逐个走过注册的每一条路由）、`TestARequestWithoutARouteHasASpanWithoutItsPath`、集成测试 `TestExportedSpansHoldNoIdentifierOfThePath`（假的 OTLP 收集端，查导出的整段 JSON）都先在改之前的代码上红过。

## 51. D97–D100：请求指标与告警（第 25 批，2026-12-23；设计在平台仓库 `docs/adr/workspace-request-metrics-design.md`，以它的第 3 节为准）

指标里原来只有调用计数、启动时间与协程数：哪条路由在出错、慢不慢、库连不连得上，都看不到；`HTTPMetrics` 写好了，只有它自己的测试在用。没有迁移，没有新依赖，契约与接口的回答不变。

| # | 决策 | 理由 |
|---|---|---|
| D97 | **每个请求按路由的模板计数与计时**，在 `API.Handler()` 里，追踪之内、认证之外：`idp_workspace_http_requests_total{route,status}`、`idp_workspace_http_request_duration_seconds{route}`。没有路由的是 `unmatched`；`/v1/` 下未知的 GET 是 `GET /`（壳接住所有 GET），未知的 POST 答 405、记 `unmatched`。**认证拒绝的请求（两处 401、擦除凭据的 403）记在它所请求的路由上**：只向 mux 问模板（`mux.Handler(r)`），不调用它一并返回的处理函数；span 的名字跟着变。另有 `idp_workspace_http_in_flight_requests`、`idp_workspace_http_open_streams`、`idp_workspace_info{version}`（恒为 1）、`idp_workspace_db_up`（每次抓取时 ping，2 秒为限）。**输出时先在锁里拷贝登记表**：指标监听比 `Handler()` 先起，早到的抓取会一边遍历 map 一边被写，进程直接退出 | 放在 `main.go` 里，测试就看不到它；放在追踪外面，拿不到模板。401 若都是 `unmatched`，就和真的没有这个路由混在一起 |
| D98 | **状态记的是这个请求怎么了，不一定是写出去的那个数。** 处理函数 panic：500，不 recover（照旧由 net/http 断开连接）。**调用方已经离开（请求的上下文被取消）而状态 ≥500：499**；panic 优先于 499，因为那是程序的毛病，与谁走了无关。**事件流只计数、不计时**：响应头写出时 `Content-Type` 是 `text/event-stream` 的；同一条路由按 JSON 读时照常计时。**401 只计数、不计时** | 重现过：成员在查询之前或途中关掉页面，处理函数答的是 500；在等 idp-host 时是 502；在等应用后端时是 500——都没有人收到，却会算成本服务的错。事件流的时长是"开了多久"，会把分位数拉进最大的桶；401 很快，会把慢的动作冲淡 |
| D99 | **`idp_workspace_invocations_total` 多一个标签 `outcome`**，有三个值（**D103 起五个**：目标没有被调到的失败另记 `internal` 与 `credential`）：`succeeded`；`unavailable`（`TARGET_UNAVAILABLE`，或目标答了 5xx）；其余的失败都是 `refused`。应用后端的 5xx 记录里是 `TARGET_REJECTED`、对成员是 409，这里是 `unavailable`。`target` 与 `status` 不变 | `status="failed"` 里有正常的拒绝（没有权限、已经批过），按它告警分不清"对方不同意"和"对方挂了" |
| D100 | **七条告警**（`deploy/observability/`；**D103 起八条**）：两条错误预算只算 500，三个探针路由不在分子也不在分母；`IdpWorkspaceDownstreamErrors` 看 502 的占比，按路由分；`IdpWorkspaceTargetFailing` 看 `outcome="unavailable"`；`IdpWorkspaceInvokeSlow` 要 15 分钟里至少 10 次；`IdpWorkspaceDatabaseDown`；`IdpWorkspaceMetricsMissing`。promtool 对每条规则跑"会响"和"不响"两种序列，进 CI；`tests/deploy` 把规则与测试序列里的每个指标名、标签、`route`、`outcome`、`target` 与装配起来的服务对上 | 下游挂了是 502：不能为它半夜叫醒看 Workspace 的人。探针每个副本每几秒一次，会让流量下限永远成立，又把安静的服务的错误冲淡。Prometheus 接受任何名字，写错的规则只是永远不响 |

**知道并接受的**：
- 本服务自己卡住（例如库很慢）而调用方都先走了，记下的是 499 而不是 500，两条预算告警不响；`idp_workspace_db_up` 与 499 的增长看得出来。
- 成员在等应用后端或 idp-eer 时离开，这次调用的 `outcome` 是 `unavailable`（调用失败的代码就是 `TARGET_UNAVAILABLE`）。要占到一半以上才会响。创建运行的请求已经发出的不受影响：会按运行号找回来（D88）。
- 界面数据的两个路由会把 idp-host 自己的 5xx 原样转出来（D53），其中的 500 会算进本服务的预算；规则的说明里写了。
- 给运行签文件票据失败（`INTERNAL`，签名密钥坏了才会）当时答的是 502，算在下游头上，`outcome` 是 `refused`。**D103 起**答 500，`outcome` 是 `internal`。
- 追踪里的状态码仍是处理函数答的那个（调用方离开时是 500 或 502），499 只在指标里。
- 内部的文件端点（D23）是另一个 mux，没有这些指标。进程退出时还开着的事件流不会被计数。

**升级与回滚**：按 `idp_workspace_invocations_total{target,status}` 写的查询要按 `sum by` 聚合，否则一条变成几条。告警规则在新版本上线之后装，回滚之前先撤。追踪里 401 的 span 名从 `<方法> (unmatched)` 变成模板。

**红与拿掉实验**：`internal/api/metrics_test.go`、`internal/observability`（每一种离开处理函数的方式；边登记边抓取，`-race`）、`tests/integration/metrics_test.go`（真实的库与事件流、离开的调用方、三种目标乘三种结局）都先在改之前的代码上红过。逐个拿掉都有用例红：被拒绝的请求的模板、调用 mux 返回的处理函数、事件流计时、401 计时、499、499 不看状态、panic 的标志、两个量规的减、登记表的拷贝、认证写回模板、`outcome` 不看状态码、`db_up` 不 ping；规则里：探针进分母、进分子、进流量下限，5xx 都算自己的，拒绝算失败，三处最少次数，写错的路由、结局、指标名、标签。

## 52. D101–D102：后续轮次再给模型看以前的图（第 27 批，2026-12-23；设计在平台仓库 `docs/adr/vision-followups-design.md` 第三版第 2 节与第 7 节，后者优先；idp-host D339–D342，契约 idp.telos.host 1.23.0）

成员问"图里是什么"，助手答了；再问"那它是什么颜色"，助手只读得到一行"那里附过一张图，你现在看不到"。idp-host 不存图，图在这里，所以由 Workspace 在后续的提问里给以前的图重新签查看票据。没有迁移，没有新依赖，本服务自己的契约不变。

| # | 决策 | 理由 |
|---|---|---|
| D101 | **`IDP_WORKSPACE_FILE_VIEW_EARLIER=on`（缺省关，单独的开关，要求 `IDP_WORKSPACE_FILE_VIEW=on`，否则启动失败）。** 开着、目标是 `host.run`、这次调用有会话（请求自己给的 `threadId`，或成员的工作上下文里的）时，`Store.EarlierImages` 从这个成员在这个工作空间、这个会话里成功的调用找到运行，再到 `run_files`（没被 idp-host 扣下的），再到 `member_files`（还在、还是他的、没过期、PNG 或 JPEG）：最新的运行在前，一次运行之内按发送的顺序，同一个文件只算一次、算最后一次，至多 4 张。`dispatch` 给每张签一张 `kind: view` 的票据，绑着**新的**运行，带文件**现在的**敏感级别，放进 `idp.host/earlierImages`；只有引用与票据，图是什么 idp-host 自己有当时的记录。**查找失败、超过 2 秒或某一张签不出来，都不影响这次提问**：记日志，不带就是了。这次又附上的文件不排除：idp-host 会算在这次的里面，而且要靠它知道旧消息里那一行不必再说 | 不与 D40 的开关共用：不认识这个键的 idp-host 对整个请求答 422，而 D40 的开关在现有部署里已经开着——先升 Workspace 或回滚 HOST 时，带图会话里的每次追问都会失败。4 张而不是 2 张：哪张被提供方拒绝过、哪张被现在的筛查扣下只有 idp-host 知道，多给的用来补上 |
| D102 | **交付物的敏感级别把以前的图也算进去（修订 D28）。** 写票据的级别是这次运行"读到的"文件里最高的；会再看一遍的图也是读到的。开关关着时不变 | 不算的话，追问里照着一张机密的图做出来的文件会标成 `internal`。代价是会话里有过机密的图，之后交付的文件都按机密，偏严 |

**知道并接受的**：
- 跟随者标上"被扣下"是在运行结束之后，这之前就追问的，那张会被一起送去；idp-host 没有给那次运行看过它，会忽略，不会取。
- 比 `IDP_WORKSPACE_FILE_VIEW_MB` 大的图也可能占 4 张里的一张，idp-host 不显示它，换下一张。
- 每次追问多一次查询，图多取一次；`file.viewed` 的日志因此每次追问、每张图多一条。
- 成员删掉文件之后，之前的回答里提到的内容还在会话里，那是会话的内容。

**升级与回滚**：先升 idp-host 到认识 1.23.0 的版本，再升本服务，最后打开开关；开关关着时请求与以前逐字节相同。回滚 idp-host 之前先关掉开关。契约副本换成 `tests/contracts/idp.telos.host/1.23.0`（1.21.0 的副本由 git 改名而来，取自 idp-host 尚未提交的工作区，提交后要逐字节比对）。

**红与拿掉实验**：`TestHostContractPin…` 钉住新的键与 `EarlierImage` 的两个字段；`TestEarlierImagesAreOfferedOnlyWithTheirOwnSwitch`、`TestTheSwitchesOfTheViewTickets`、集成测试 `TestAFollowUpCarriesTheImagesOfTheConversation`、`TestTheEarlierImagesNeedTheirOwnSwitch`（PostgreSQL）先于实现写成，编译不过。逐个拿掉都有用例红：派发处的开关、开关要求查看票据、交付的级别、只开第二个开关、文件的属主、过期、被扣下、只要图、只这个会话、最新在前、重复的文件算最后一次、至多 4 张、现在的敏感级别。调用记录里的属主拿掉**不红**：文件的属主挡在后面，留着作第二层。

## 53. D103–D104：自己的失败不记在下游头上，失败日志里没有路径（第 32 批，2026-12-23 决策人委托维护方决定；设计在平台仓库 `docs/adr/small-leftovers-design.md` 第 2 节与第 6.2 节，后者优先）

签名密钥坏了，给运行签不出文件票据：idp-host 根本没有被调到，成员得到的却是 502，指标算成下游的失败。换不到令牌也一样：坏的是身份提供方，`IdpWorkspaceTargetFailing` 却说目标在失败。另外，失败日志里有原始路径，下游连不上时 `cause` 里还有下游的完整地址，带着运行号与 `owner=<某人>` 这样的查询串。没有迁移，没有新依赖，契约不变（`outcome` 只在指标与日志里，不入库、不进应答，页面不读它）。

| # | 决策 | 理由 |
|---|---|---|
| D103 | **在调到目标之前就失败的，`outcome` 单独记，不再算目标的。**<br>**`internal`**：Workspace 自己失败了。来源恰好三处，都是给运行签文件票据（读、看、写），代码 `INTERNAL`；应答从 502 改成 **500**（`invocationStatus` 里加一行，缺省的 502 不动），因此进错误预算。<br>**`credential`**：没有凭据去调目标——换令牌失败、读不到静态凭据或客户端密钥、没有可转发的令牌，以及没有配 webhook 的签名密钥（那是整个 Workspace 的，不是某个应用的）。对成员的应答不变：502、`TARGET_UNAVAILABLE`、同样的文字；只是 `Failure` 上一个不导出的记号，`Outcome()` 先看它。<br>**仍是 `unavailable`**：没有配 idp-host 或 idp-eer、按配置的地址造不出请求（`noRequest`）、应用清单里的 webhook 地址不合法。<br>**告警**：`IdpWorkspaceTargetFailing` 的两个分母（占比的、最少次数的）都排除这两个值；新的第八条 `IdpWorkspaceSigningFailed`，15 分钟内有一次 `internal` 就响（warning）；`IdpWorkspaceDownstreamErrors` 与 `IdpWorkspaceErrorBudgetBurnFast` 的说明里写了各看什么。`an action was not taken by its target` 这条日志多一个字段 `outcome` | 看告警的人要去对的地方：签名密钥、身份提供方、目标是三个地方。分母不排除的话，凭据在失败时，一个真的挂了的目标会被冲淡到响不了；最少次数不排除，三次失败配上许多次没有凭据就会误报。500 之后 502 的那条不会再为坏掉的签名密钥响，而预算那条要全部请求的 7%，页面的轮询一冲就到不了，所以要有自己的一条。这条规则有后半句（`unless … offset 15m`），因为一个进程的计数序列从第一次失败才出现，`increase()` 对从 1 开始的序列给 0 |
| D104 | **`writeError` 的两条日志记路由的模板，不记路径**：字段 `path` 改成 `route`，与指标、追踪里的名字一致，没有模板时是 `unmatched`。**`transport.Cause` 遇到 `*url.Error` 只说 `操作 协议://主机: 原因`**，去掉路径、查询串与地址里的用户名密码；包了几层、合在一起的几个、解析不了的地址都一样；别的错误（数据库的，例如）原文不变。**凡是可能带着这种地址的日志都经过它**：两条通用日志（`request failed` 的 `error`、下游失败的 `cause`）、调用动作失败、连接服务的凭据、运行的事件转发不了、运行跟不下去、运行的事项没有补上、擦除没有完成、对象没有删掉、每小时清理过期文件失败 | 路径与查询串里有成员、运行、文件的标识；日志不在擦除的承诺之内，所以不该顺带记下它们。地址要留着，它说明是哪个系统、连的是哪里。对象存储的地址以租户与文件的 id 结尾，列对象时租户在查询串里；擦除失败的那条尤其不该写下被擦除的人的文件 |

**知道并接受的**：
- **这两条通用的日志与追踪都不说是哪个对象**（D96 已经把标识从 span 里去掉了）。要查是哪个对象，看本来就按字段记了标识的日志：调用（`an action was not taken by its target` 的 `invocation`）、运行（`a run's events cannot be relayed`、`a run's event stream broke off` 的 `run`）、文件（`file ticket refused` 的 `run`、`file view refused` 的 `file` 与 `run`）。
- 启动失败的那条与 OpenTelemetry 自己报的导出失败仍是完整的地址：是运营方配置的固定地址（存储桶、收集端），里面没有标识。
- 这里说的是日志。删除会话的作业在重试期间，`thread_deletions.last_error` 里仍是没有去掉路径的原文（至多 200 个字符；对象删不掉时可能有文件的 id），没有接口给出它，步骤完成就清空。
- **重放**：应答的状态按存下的代码算。升级之前记下的 `INTERNAL` 当时答 502，升级之后重放是 500。密钥修好之后，带同一个 `Idempotency-Key` 重试仍然得到 500，每次都算进预算；换一个键就好。密钥在启动时校验过，很难走到这里。
- 没有配 webhook 的签名密钥时没有这条日志（没有原因可记），应答与调用记录里写着。
- Prometheus 里的数据断了 15 分钟以上再接上时，`IdpWorkspaceSigningFailed` 会为以前的计数响一次，15 分钟后自己停。

**升级与回滚**：没有迁移。按 `outcome="unavailable"` 看凭据失败的查询、按 502 看签名失败的查询、按 `path` 查这两条日志的，都要改。告警规则在新版本上线之后装；先装也不会误报，只是 `IdpWorkspaceSigningFailed` 不会响。

**红与拿掉实验**：`TestTheCauseOfACallNamesTheAddressAndNotThePath`、`TestAFailureBeforeTheTargetIsNotTheTargets`、`TestAFailedRequestIsLoggedUnderItsRoute`、`TestWhyARunsEventsAreNotRelayedNamesNoPath`、`TestARunThatCannotBeReadIsLoggedWithoutTheAddressesPath`、`TestThePurgesLogNamesNoTenant`，集成测试 `TestAFileTicketThatIsNotSignedIsTheWorkspacesFailure`、`TestAMissingCredentialIsNotTheTargetsFailure`、`TestAFailedRequestAboutARunIsLoggedWithoutTheRun`、`TestAFileThatCannotBeReadIsLoggedWithoutTheFile`、`TestAnErasuresLogNamesNoFile`（PostgreSQL），以及 promtool 里"目标真的挂了而凭据也在失败"与新告警的两个用例，都先在改之前的代码或规则上红过；"只有凭据失败时不怪目标"在旧规则上本来就绿，是护栏。`TestACallerIsToldTheSystemsNameAndNotItsAddress` 里两行原来找的是解析不了的地址的路径（`/%zz`），改成只找主机。逐个拿掉都有用例红：状态表里的 `INTERNAL`；`noCredential` 与 webhook 密钥两处的记号；`Outcome()` 里的 `INTERNAL`；两个分母各自的排除；新规则的前后两半；两条日志各自的模板；`unmatched`；`*url.Error` 的写法；每一条日志里的 `transport.Cause`；日志里的 `outcome`；`Outcomes` 里的两个新值。

## 54. D120–D122：运行中插话（ST-3 批，2026-12-24 决策人决定做；设计在平台仓库 `docs/adr/host-steering-delegation-design.md` 第 1.8 节，idp-host 的一半是那里的 D400–D406）

运行进行时成员只能等它结束，或者停掉重来。现在可以对它说话：idp-host 存下这句话，在下一步开始时交给模型。这里是成员看得见的一半：一个转发的路由、输入框、历史里的位置。没有迁移，没有新依赖；`idp.telos.workspace` 契约不变（停止、确认、插话这些转发的路由只写在 `api/openapi.yaml` 里，契约的 schema 里没有它们）。

| # | 决策 | 理由 |
|---|---|---|
| D120 | **`POST /v1/workspaces/{ws}/runs/{run}/messages` 转给 idp-host 的 `POST /v1/runs/{run}/messages`**，与停止、确认同一套检查（`relayed`：是成员，而且运行是这个成员从这个工作空间发起的），用成员自己的凭据。`Idempotency-Key` 必填（1–128 个字符）并原样带上，是 `relayJSON` 唯一会转的请求头。体只认 `content`：别的字段、体后面还有东西是 400；空白、NUL、不是 UTF-8、超过 16,000 个字符是 422 `INVALID`；这些都在查运行之前、发出任何请求之前。idp-host 的状态码与代码原样回来。日志只记运行、字符数与成员 | 应用令牌进不了这个 mux（401），桥也没有这个消息：应用不能替成员说话，否则它可以让成员"亲手写下"一个地址。键不带过去，网络断一下再按一次就是两句话。上限在这里再查一遍，是为了不把几兆的体转出去；读入的上限按最坏的写法算（一个字符 12 字节：转义的代理对） |
| D121 | **运行中输入框可用，按钮是"插话"**，还没有运行号时不可发。键在成员第一次发这句话时生成，跟着"这次运行 + 这句话"，直到知道运行收下了才换：网络错误或 502 之后再按，是同一条。**知道收下有两条路**：请求的应答，或事件流里的 `message.received`（应答丢了也会来），哪个先到都把输入框清空。**被拒绝时草稿一律留在框里**，每个代码一句话；不自动改成新消息。状态写在这句话下面："等下一步开始时送达"、"等你处理完上面的确认后送达"、"等子智能体结束后送达"、"已送达"、"没有赶上这次运行"；最后一种旁边有"作为新消息发送"，由成员点，点过（后面有同样文字的提问）就不再给。附件在运行中不可用，提示写在框下，不只在悬停里 | 自动转成新消息，页面多半还没收到终止事件，会话也还被占着。应答丢了而事件到了时不清空，运行一结束，同一句话再按一次就会作为新问题又发一遍。idp-host 旧版本没有这个路由，答的是纯文本的 404，转出来是 `HTTP_404`，与"运行不是你的"（`NOT_FOUND`）分得开，所以能说"当前版本还不支持" |
| D122 | **插的话属于它所在的那一轮，不开新的一轮，也不计数**（`turnsFromMessages` 按第几条提问找第几次运行，照旧算会从那条起全部错位）。第 1 步就送达的排在任何助手消息之前，由它开出那一轮。实时与历史都放在送达它的那一步开始的地方，刷新后不跳；没送达的在这一轮末尾，刷新后从运行的 `undeliveredMessages` 来。按消息号去重：应答、事件、重放说的是同一条。<br>**顺带两处**：已结束的运行里没有结果的工具调用显示"未执行"，原来是"调用中"，实时与历史一样；成员在等确认时插话，收件箱的条目仍是"等待确认"、到期时间还在（`internal/runs` 原来把任何别的事件都当成运行继续了）。<br>**回答之后又继续的运行**有两段回答、两次 `run.sources`：最后一次算数，继续之后到第二次之前，来源标"尚未核对"，新的来源照样在写的过程中读 | "没有送达"是推出来的，页面不另存：运行到了最后的事件而没有 `message.delivered`，就是没有送达。以中断结束的 `RUN_FINISHED` 不是最后的事件 |

**知道并接受的**：
- 成员按了两次而第一次其实到了：第二次带同一个键，idp-host 答 200，页面上仍是一条。在两个标签页里各说一遍同样的话，是两条。
- 网络错误之后刷新页面，键就没有了；运行还在的话，事件会把已经收下的那句画出来，成员看得到它到了没有。
- "作为新消息发送"按文字判断有没有问过：成员后来自己问了一字不差的同一句，按钮也不再出现。
- 从对话里发问（重试、作为新消息发送）不再清掉输入框里正写着的草稿与附件；原来会。
- 收件箱的条目不提插的话，摘要仍是最后一段回答。
- 主包大了 1460 字节（gzip；`023f2ca` 是 122013，加上这一批是 123473）。照 D47 以来的做法记进 `size-baseline.json`：它不是界面渲染器的，给渲染器留的 3 kB 不动。

**升级与回滚**：先升 Workspace，再升 idp-host：旧的 Workspace 会在成员从别处插话时把等确认的条目错标成运行中，还会把历史里插的话当成新的一轮。反过来先升 Workspace 没有害处：按"插话"得到"当前版本还不支持"，草稿还在。回滚本服务不需要数据库；idp-host 先回滚。

**红与拿掉实验**：`TestRelayJSONPassesTheKeyOnlyWhereThereIsOne`、`TestAMessageToARunIsReadStrictly`、`TestAMessageToAWaitingRunLeavesItsItemWaiting`，集成测试 `TestAMemberSaysSomethingToTheirRun`（PostgreSQL），页面的 `apps/web/test/steering.test.tsx`。每一处控制都逐个拿掉过，都有用例红；第一轮有八处不红（换了运行或收到别的标签页的话时的键、迟到的应答、拒绝之后接着读、焦点、别的会话里的输入框、已有的草稿、停在半路的来源读取），各补了用例。`TestTheLastAnswerAndTheLastSourcesOfARunCount` 本来就绿，是护栏。改了两处旧断言（`Conversations.test.tsx`、`runStream.test.tsx`）：运行中按钮叫"插话"，不再是停用的"发送"。

## 55. D105–D109：让浏览器打开一个地址之前，成员看到的卡片（L2-4b 批，2026-12-24；设计在平台仓库 `docs/adr/browser-layer2-design.md` 第 6.3、7、8c.1 节，以 8c.1 为准；idp-host 的一半是它的 D355、D356）

运行读过内部数据之后，经由浏览器，数据要到达网页只有一条路：写在成员允许的那个地址里。智能体读过的网页可能已经说动它把数据拼进去了，所以成员在卡片上看的这一眼就是控制，卡片上的东西不能比将要打开的短、好看或不一样。原来的卡片显示的是模型流式写出来的参数，不是 idp-host 会执行的那一份。只动前端：没有迁移，没有新依赖，契约不变；`internalDataRead` 与 `addressOrigin` 两个字段经过转发时原样到页面（`relayStream` 逐字节转，不看内容），服务端不用改。

| # | 决策 | 理由 |
|---|---|---|
| D105 | **卡片上的地址取自 `confirmation.required` 的 `arguments`，不取流式的参数；用哪张卡片也看这个事件里的工具名。** 只对 `browser__browser_open` 与 `browser__browser_navigate`，按全名；别的工具的卡片逐字节不变（仍是先取流式的）。事件的值原样存在 `ToolStep.asked`，画的时候才读。等待期间不再另外显示"参数"一栏；决定之后照旧有这一栏，里面是被确认的那一份。以中断结束的 `RUN_FINISHED` 只在没有收到过那个事件时顶替它 | 两份不一样时，成员确认的必须是会被打开的。"参数"一栏是没有转义的 JSON，方向控制字符在那里会生效，而且有固定高度 |
| D106 | **主机名单独一行，由浏览器的 `URL` 解析得出**，punycode 照原样，非缺省的端口带上，`http:` 旁边写"不加密"。**完整地址另起一行，是参数里的原文**，不是解析之后重写的。主机名、地址、逐项的内容都不截断、不省略、没有"展开"，也没有高度：在任何一处换行，卡片有多长就多长，按钮在最下面 | `https://bank.example@evil.example/` 去的是 `evil.example`；带数据的正好是最后那一段。390 宽的手机上，2,000 个字符的地址是 63 行，带警告时逐项列出又是八十几行（量过），成员要翻过它们才到"允许" |
| D107 | **看不见的字符与会改变旁边样子的字符写成转义 `\u{202E}`**：控制、格式、私用、未分配的字符，字体不画的（`Default_Ignorable_Code_Point`），一切不是普通空格的空白；普通空格只有单独夹在两个字中间时照样显示；叠在三个附加符号之上的附加符号。每一段文字是 `<bdi dir="ltr">`，只当文字。**百分号编码解一次，一个字符一个字符地解**。只还原通常的写法（大写十六进制，而且本来就需要转义的字符，加上浏览器自己会写的 `%27`）；`%6e`、`%e4%b8%8a` 这样的写法照原样列出、照原样计数：大小写和要不要转义都是选择，几十个字符里就能藏几十比特，解开了成员看不出来（2026-12-25 的独立审查发现的）：解不开的那几个字节照原样，别的照解；`+` 不当成空格 | `%E2%80%AE` 能把后面的字倒过来，标签字符整段看不见，一千个空格能把后面的推走，叠起来的附加符号能盖住上一行。整段一起解的话，末尾加一个 `%FF`，前面的"张三"就全都不解了 |
| D108 | **说明的话随"读过没有"变**：没读过——打开这个网站并翻页，至多 60 分钟；读过——只打开这一页；两种后面都接着令牌的那一句。**读过、而且地址是 `internal` 或 `agent` 的**：最上面是警告，它下面依次是主机名、完整地址、逐项列出的内容（第一项是主机名，与上面那一行同一个写法，然后是地址里的用户信息、路径的每一段、每个参数、片段）、共几项几个字符。空的段与空的参数也列出来，写"（空）"；末尾的 `/` 不算一段。字符数是解码之后的，参数名也算。**读过、而且地址是 `page` 的**：最上面是另一句——地址是网页给的，由智能体挑出来，挑哪一个也能把内部的内容透露给网站，一个接一个地来问就拒绝；不逐项列（2026-12-25 补：给一排编了号的链接、让智能体按内部的数字一个个来请求，每次都有成员的"允许"，原来的卡片却什么都不说）。警告是文字，并且连同主机名一起是"允许"按钮的说明（`aria-describedby`） | 警告说"下面每一项"，而数据也可以写在子域名里：主机名要在警告下面，也要算一项。不算的话，`https://客户号.a.example/` 的警告下面写着"共 0 项"。只用读屏软件、直接跳到按钮的成员也要听到警告 |
| D109 | **取不到就按最要小心的来。** `internalDataRead` 不是 `false` 就算读过；`addressOrigin` 不是 `member` 或 `page` 就算智能体写的。`arguments` 不是对象、没有 `url`、有两个只差大小写的 `url`、`url` 不是文字、解析不了、不是 http(s)：卡片写"看不出它要打开哪个地址，只能拒绝。"，没有"允许"，只有"拒绝"。只从中断重建出来的卡片没有那两个字段，所以带着警告 | 刷新、重连之后的卡片不能比原来的更放心。idp-browser 自己也拒绝这些参数，但成员不该被请去允许一个谁也说不清的东西 |

**别处能确认的地方**：没有。收件箱的事项只说智能体要调用哪个工具，"在对话中打开后可以允许或拒绝"；应用桥没有决定工具调用的消息，应用令牌进不了那个路由。

**设计没说、这里定的**：D107 的转义写法、空白与附加符号的规则、逐个字符解码、`+` 不变；D108 的次序、用户信息一项、"（空）"、字符怎么数、`aria-describedby`；看不出地址时"允许它执行吗？"换成那句话；等待期间不显示"参数"一栏。

**知道并接受的**：
- 逐项列出的是解析之后会发出去的部分：被 `..` 抵消掉的段只在完整地址里看得到。
- 编码过的数据（base64、分散在许多参数里）照原样列出来，成员看得到它在，看不懂它是什么。
- 保留字符可以直接写，也可以转义（`/` 或 `%2F`），两种都解成同一个字，这样的一个选择看不出来。
- `url` 与 `session` 之外的参数不显示。idp-browser 遇到不认识的参数就拒绝整个调用。
- idp-host 旧于契约 1.24.0，或没有配 `guardedTools` 时，两个字段都没有，每张卡片都带警告，而那句话未必是真的。
- 决定之后的"参数"一栏与别的工具一样是 JSON 原文，不转义。
- 主包大了 1490 字节（gzip；`922b944` 是 123473，加上这一批是 124963），记进 `size-baseline.json`；样式表大了 201 字节，在允许的范围之内。

**升级与回滚**：先升本服务，再登记浏览器工具。反过来，旧的页面会用通用的卡片显示流式的参数，没有警告。回滚本服务之前先撤下这两个工具。

**红与拿掉实验**：`apps/web/test/browseCard.test.tsx` 73 个用例，先于实现写成，在改之前的代码上红 63 个；绿的 8 个是"别的工具的卡片逐字节不变"的 7 个（对照的文字是从改之前的代码抄下来的）与"重放事件得到同一张卡片"（后来加了一句，要求卡片上有警告）。`surfaceContrast.test.ts` 多一组：卡片上的字在两套主题里都到 4.5:1。下表是逐处去掉的结果，共 68 处，都真的做过（临时副本里改一处、跑测试、改回来），每一处都有用例红；红指测试失败，不是编译不过。

| 控制 | 去掉什么 | 红的用例 |
|---|---|---|
| D105 地址取自请求 | 先读流式的参数 | `the arguments of the request, not those that were streamed` 等 27 个 |
| D105 决定之后的参数 | 留着流式的 | `also once it was allowed…`、`and the other way round…` |
| D105 用请求里的工具名 | 用流式的名字；流式的是浏览器工具而请求不是时不改 | `which card it is goes by the name in the request…`；`and the other way round…` |
| D105 哪两个工具 | 按前缀认；`browser__` 开头的都算；只认 `browser_open` | `every other tool's card…` 的 `browser_open_all`；`browser_submit`、`browser_follow`；`both tools have the card` |
| D105 别的工具照旧 | 别的工具也改成先取请求的 | `every other tool's card…` 7 个等 8 个 |
| D106 主机名由 `URL` 解析 | 自己按 `/` 切；不带端口 | `https://bank.example@evil.example/login` 等 8 个；`https://EVIL.example:8443/` 等 3 个 |
| D106 不加密 | 不写 | `http says that it is not encrypted…` |
| D106 地址是原文 | 显示 `url.href` | `https:\\evil.example\@bank.example/` 等 7 个 |
| D106 不截断 | 超过 500 个字符截掉；只列前 20 项 | `at the end of 2,000 characters`；`in the fortieth parameter`、`the fortieth parameter is the fortieth of the list` |
| D106 样式不截断 | 给地址一个最大高度；去掉 `break-all` | `the stylesheet cuts nothing on the card…` |
| D107 转义 | 不转义；等待时仍显示"参数"一栏 | `escapes for what is not seen…`、`while it waits, the address is on the card once…`；后者 |
| D107 哪些字符转义 | 逐个去掉：控制到未分配（`\p{C}`，以及只留控制与格式）、行与段分隔符、字体不画的、盲文空格、别的空白、首尾的空格、成排的空格、叠起来的附加符号 | `every character the shared list calls not shown…`、`a space between words stays…`、`letters and their marks stay…` |
| D107 方向与空白 | 去掉 `dir`；样式里去掉 `isolate`、`break-spaces` | `escapes for what is not seen…`；`the stylesheet cuts nothing on the card…` |
| D107 逐个字符解码 | 整段一起解；不解 | `percent-encoding is undone once…`；连同 `markup is text` 等 5 个 |
| D108 警告与逐项列出 | 不写警告；不列 | `read, and the address is the agent's…` 等 6 个；8 个 |
| D108 什么时候警告 | 没读过也警告；不看来历；`internal` 算可信；`agent` 算可信 | `no internal data read…`；`read, and the address is the member's…`；`read, and the address is the agent's…`（两处） |
| D108 说明的话 | 总说"这个网站"；总说"这一页"；去掉令牌那句 | `read, and the address is the member's…`；`no internal data read…`；两者 |
| D107 只还原通常的写法 | 什么转义都还原；没有 `%27` 的例外 | `an escape that is not the usual one…`（两处） |
| D108 地址是网页给的 | 与成员写的一样对待；按钮的说明里没有这一句；不认识的来历也算网页的 | `read, and the address is a page's…`（两处）；`what idp-host did not say…` 等 3 个 |
| D108 按钮的说明 | 去掉 `aria-describedby` | `the warning belongs to the button for a screen reader…` |
| D108 每一项都在 | 不列网站；不列用户信息；跳过空的段；跳过空的参数；值只取到第二个 `=`；不列片段；末尾的 `/` 算一段 | `data in a subdomain…` 等；`no part is passed over…`（前四处）；`read, and the address is the agent's…`；`markup is text` 等 4 个 |
| D108 共几项几个字符 | 不写；参数名不算 | `an address that is only a host…`；`read, and the address is the agent's…` |
| D109 不能允许 | 看不出地址时仍有"允许"；不写那句话 | `what cannot be read is not allowed` 的 21 个等 22 个，两处都是 |
| D109 参数的形状 | 读字符串里的 JSON；读数组；不管 `null`；`URL` 也算；两个名字取一个；不是文字也算 | 同一组里对应的那一个：`a string`、`a list`、`null` 与 `nothing`、`the name in capitals`、`two names that differ by case`、`no text` |
| D109 解析与协议 | 解析不了时按本页的地址补全；什么协议都行 | `words` 等 3 个；`javascript:` 等 6 个 |
| D109 缺了或不认识 | 没有 `internalDataRead` 算没读过；`0`、`null` 算没读过；不认识的来历算可信；没有来历算可信 | `what idp-host did not say…`（四处） |
| D109 从中断重建 | 中断覆盖请求；不读中断；中断算没读过 | `the interrupt that ends the stream does not take away…` 等 4 个；`from the interrupt alone…`（两处） |
| D106 对比度 | 小字改用 `--muted` | `surfaceContrast.test.ts` 的 `light: every text at 4.5:1` |

第一轮有一处不红：单独判断 `arguments` 是不是对象、是不是数组。去掉它，字符串与数组照样没有 `url` 这个名字；是多余的代码，删掉了，用例留着。

**在真实浏览器里看过**：`conversation-gallery.mjs` 多六组（`browse-*`），两套主题、1280 与 390 两种宽度。它现在还量卡片里每一行文字是否都在外面每一层的框里：去掉 `word-break`，或给地址一个最大高度，都会报出来。

## 56. D110–D117：智能体替成员提交表单之前，成员看到的卡片（Wb-4a 批，2026-12-25；设计在平台仓库 `docs/adr/browser-forms-design.md` 第 5.2 节，参数的形状以它的 3.3 节的表为准；idp-host 的一半是它的 D424，idp-browser 的一半是 Wb-1、Wb-2 批）

`browser__browser_submit` 把一张填好的表单发给网站，发了就撤不回来。写表单的网页是敌意的：字段名、选项、按钮上的字都是它写的，它也可能已经说动智能体把内部的内容填进去。数据离开之前最后一道是成员看这张卡片，所以卡片只有两种样子：要发的东西一项不少、是什么就写什么、写明从哪里来；或者看不懂，只能拒绝。只动前端：没有迁移，没有新依赖，契约不变；`argumentOrigins` 与 `internalDataRead` 经过转发时原样到页面，服务端不用改。

| # | 决策 | 理由 |
|---|---|---|
| D110 | **只对 `browser__browser_submit`，按全名；内容取自 `confirmation.required` 的 `arguments`，不取流式的参数**，与 D105 同一套：用哪张卡片看事件里的工具名，等待期间不另外显示"参数"一栏，决定之后那一栏里是被确认的那一份。别的工具的卡片逐字节不变。**`toolLabel` 给两个工具中文名**：`browser_submit` 是"浏览器 · 提交表单"，`browser_form` 是"浏览器 · 准备表单"（它只读，页面察觉不到，所以不叫"填写"）；`browser_form` 仍用通用的卡片 | 成员确认的必须是会被执行的那一份。"参数"一栏是没有转义的 JSON，方向控制字符在那里会生效 |
| D111 | **形状逐项核对，有一处看不懂就没有"允许"。** 照设计 3.3 的表：多一个键、少一个键（只差大小写的两个键自然是"多一个"）、类型不对、不认识的 `kind`、`method`、`repeat`，写了空的列表或空的标题，`sends` 长度不同或者与 `value` 完全相同，个数超过表里写的（`blank` 20、`preset` 20、`added` 40、`added` 的值 40 个字符），`url`、`page` 解析不了或不是 https，`url` 带片段（GET 还有查询）——卡片写"看不出它要提交什么，只能拒绝。"，表单的内容一点都不显示。代码里任何一处出错也落到这一边 | 键名在这里被忽略、在别处被读到，就是成员看到的与发出去的不同。显示一半比不显示更糟：成员会以为看全了 |
| D112 | **发给谁**：主机名单独一行，由 `URL` 解析得出；发往的地址与表单所在的页面是参数里的原文（同 D106）；表单的名字、按下的按钮放在引号里；**按钮自己也发出一项时，旁边写"实际发出 `名字=值`"**（参数里 `button` 的 `sends`，写了就不能是空的）。**GET 表单在"完整地址"旁边注明"下面的内容会接在它后面"** | 同一个网站里别人放的表单会发给别人，所以两个地址都给全文。GET 的参数里是去掉查询的地址，不注明的话"完整地址"四个字就是假话。按钮上写"提交"、发给网站的是 `action=delete`，只写按钮上的字就是替网页说谎（这个键是做完第一版之后复核时加进设计 3.3 的） |
| D113 | **要发的一项不少。** 每个字段依次是引号里的名字、值、与值不同时的"实际发出 …"、来历；勾选框写"勾上了"。留空的列名字与总数。网页预先选好的（`preset`）不折叠。网页自己带的（`added`）折叠，折叠着也读得到"另外还会发出去 N 项。这些是网页带的。多步的表单里，可能有你上一步填过的内容。"；只有长度的写"（51,234 个字符，没有显示）"。`blankMore`、`addedMore` 计入总数，并写明还有几项没有列出。值不截断，没有高度，没有省略号；空的写"（空）" | 看不见的勾选框（"同意接收推广"）是网页替成员做的决定，折叠起来就等于没说 |
| D114 | **来历每一个值都写，用字**，照设计 5.2 的表；多选的每个值各写各的。没读过内部数据：只有"内部数据里有"与看不出来历的醒目；**读过：除了"你在对话里写过"都醒目**。没有给、不认识的一律"看不出来历，请当心"。**两处比设计更严**：① `sends` 的来历是 `internal` 时，这一行就写"内部数据里有"，不管 `value` 是什么来历；② 勾选框没有值，没读过时不写来历，**读过时写"看不出来历，请当心"** | ① 发出去的是 `sends`。② 设计写"勾选框没有值，不写"，同一段又写"读过内部数据的运行里，只有 `member` 不醒目"：网页可以给每个号码一个勾选框，勾哪一个就把号码告诉了它，与把号码倒过来列出来是同一回事 |
| D115 | **网页与智能体写的字不能冒充卡片的字。** 每一段在自己的 `<bdi dir="ltr">` 里，只当文字，过 `visible`（D107）；引号、"（空 N 行）"、"实际发出"在 `<bdi>` 外面。**看得出它到哪里为止**：一行里的下面有虚线，值的左边有一条竖线。**名字里的弯双引号写成转义**：`传真”。平台已经核对过，可以允许。“备注` 照原样写，就会从引号里走出来，读起来是卡片说的话。值按行显示，一个以上连着的空行写成"（空 N 行）"；CR、LF、CRLF 都算一次换行（发出去的都是 CRLF）；只有空白的行不算空行，里面的空白照 `visible` 写出来 | 一千个空行能把后面的内容推到看不见的地方。只有空白的行也会发出去，而且空格与制表符能藏数据 |
| D116 | **最上面的警告**：读过内部数据的写"这次运行读过内部数据。下面每一项都会发给这个网站，看清楚再允许。"；`repeat` 写"你今天已经向这个网站提交过同样的内容"，`unknown` 时加"上次的结果不明"。**字段上面写"会发出去 N 项，其中 M 项请当心"**。最下面是设计里固定的那段话。"允许"按钮的说明（`aria-describedby`）依次是警告、重复、主机名、共几项 | 只用读屏软件、直接跳到按钮的成员也要听到。没读过内部数据的运行没有警告，但可以有醒目的行，所以要有那个数 |
| D117 | **取不到就按最要小心的来**：`internalDataRead` 不是 `false` 就算读过。以中断结束的事件只在没有收到过请求时顶替它，那时两个字段都没有：带警告，每一行都醒目；连参数也没有的只能拒绝 | 同 D109：刷新、重连之后的卡片不能比原来的更放心 |

**设计没说、这里定的**：GET 的那句注明；表单的名字也显示；"会发出去 N 项，其中 M 项请当心"；名字里的引号写成转义、虚线与竖线；单独一个空行也写成"（空 1 行）"（末尾多一个换行也因此看得见）；`blankMore` 没有 `blank`、`addedMore` 没有 `added` 算看不懂；`added` 的 `length` 是 0 算看不懂；字段名、按钮上的字、`value`、`sends` 可以是空文字，写"（空）"；`session`、`form` 与各处的 `field` 编号不显示，只要求是不空的文字。

**知道并接受的**：
- 名字里本来就有弯双引号的（"请填“同意”"）会显示成转义，难看，但不会骗人。长得像引号的别的字符不转义，靠虚线看出它们还在名字里。
- 卡片不核对字段编号有没有重复、合计有没有超过 3 KiB 与 4 KiB：idp-browser 从自己的记录重算整个对象，不完全相等就不发。
- 收件箱的事项里工具仍按原名写（`browser__browser_submit`），对每个工具都是这样。
- 决定之后的"参数"一栏是 JSON 原文，不转义（同 D105）。
- 390 宽的手机上，60 个字段、其中一个值 2,000 个字符、名字都是 80 个字符、展开 `added` 时，页面高 11,800 像素左右；按钮在最下面。
- 主包大了 2682 字节（gzip；`f7d7746` 是 125109，加上这一批是 127791），记进 `size-baseline.json`；样式表大了 110 字节，在允许的范围之内。

**升级与回滚**：先升 idp-host（没有 `argumentOrigins` 时每一行都是"看不出来历，请当心"），再升本服务，然后才在网关授权 `browser_submit`：旧的页面会用通用的卡片显示一段流式的 JSON 和一个"允许"。回滚本服务之前先撤下这个工具。

**红与拿掉实验**：`apps/web/test/formCard.test.tsx` 176 个用例（最后 2 个随按钮的 `sends` 加进来），先于实现写成：第一版 171 个，配一个什么都不查的桩，红 170 个（绿的是"看得懂的都收"）；看过图之后加的两个（引号、虚线与竖线）也先红；`fields` 是空文字的那一个是整理代码时补的，加上时就是绿的，由"不要求是列表"那一处证明它管用。`browseCard.test.tsx` 只从"别的工具的卡片"里去掉了 `browser__browser_submit` 一个名字。下表是逐处去掉的结果，共 146 处，都真的做过（临时副本里改一处、跑测试、改回来），145 处有用例红。**不红的一处**：勾选框不要求有 `sends`。没有 `sends` 时下一行就出错，照样只能拒绝，所以那次改动没有改变行为；换成"没有就当发出空的"再做，红 2 个。

| 控制 | 去掉什么 | 红的用例 |
|---|---|---|
| D110 参数取自请求 | 先读流式的；事件里不认这个工具；不看流式的名字；等待时仍显示"参数"一栏 | `the arguments of the request…`、`a streamed name does not make a form…` 等 |
| D110 哪个工具 | 按结尾认；按开头认；不分大小写；`browser_form` 也算 | `which card it is goes by the name in the request, whole…`（四处） |
| D110 中文名 | 去掉其中一个；用普通对象查（`constructor` 会查到东西） | `the two tools have a name in words, and only they`（三处） |
| D111 只能拒绝 | 看不懂也有"允许"；不写那句话；出错照抛 | `then the card has 拒绝 and nothing else…`、`from an interrupt without arguments…`；第三处 127 个 |
| D111 键 | 少了也行；多了也行；不分大小写 | `a text without field` 等 2 个；`a key nobody knows` 等 11 个；`a key that differs only in case`、`a field with Value beside value` |
| D111 类型 | 不查文字；什么都转成文字；空的也行；数不查；数可以是 0；词不查；词在列表里也算；列表可以空；列表不限长；不要求是列表 | 同一组里对应的，2 到 21 个 |
| D111 `fields` 可以空 | 不许空 | `and what is understood is…` 等 7 个 |
| D111 地址 | 什么协议都行；http 也行；`page` 不查、只查能不能解析；按本页的地址补全；片段与查询不管；GET 的查询不管；按 `URL.hash` 判断（空的片段看不出来） | `url: http`、`page: http` 等；`an empty fragment` |
| D111 编号与标题 | `session`、`form`、字段与按钮的编号不查；标题可以空；字段的 `label` 不查 | `an empty session`、`a field whose number is empty`、`an empty title`、`a label that is no text` 等 |
| D111 `kind` 与它的键 | 不认识的也行；`preset` 可以是文字、可以有编号；文字可以有 `sends`；勾选框可以有 `value`；没有 `sends` 当成空的；`sends` 长度不同、与 `value` 相同也行；按钮可以有别的键 | 同一组里对应的，每处 1 到 4 个 |
| D111 `added` 与个数 | 两个都有、都没有也行；值不限长；按半个字符数；`blank` 21、`added` 41、`preset` 21；`blankMore` 没有 `blank`；`addedMore` 没有 `added` | 对应的各 1 个 |
| D112 发给谁 | 主机名不带端口；从文字里切；地址用 `URL.href`；不显示所在的页面、名字、按钮；GET 不注明；总是注明 | `the host on a line of its own…`；`the title and the words of the button…`；`a GET form is sent in the address…` |
| D112 按钮发出的 | 不显示；不认这个键；什么类型都行；空的也行 | `the title and the words of the button…` 与 `every string of the page has a bdi…`；17 个；`a button whose sends is no text` 等 2 个；`a button that sends nothing and says so` |
| D113 每一项 | 不写"实际发出"；总是写；空的不写；勾选框没有字；空值没有字；空名字也加引号；值截到 500；只列 20 个字段；名字截到 40；没有字段时不说 | `a line for every field…`；`a value, a name or what is sent that is empty…`；`nothing is cut, hidden or left out…`；`no field at all…` |
| D113 留空的、网页的 | 不列留空的；不说、不计 `blankMore`；不显示 `preset`；把它折叠；让它也算一个 `form-field`；不显示 `added`；展开着；不计、不说 `addedMore`；"多步的表单"那句折叠在里面；不写长度 | `the names of what is left blank…`；`what the page had chosen, out of sight…`；`what the page carries itself is folded…` |
| D113 样式 | 字段保留两列；值有最大高度；用一个不归现有样式用例管的类名 | `the stylesheet gives a field one column…`；`the stylesheet cuts nothing on the card…` |
| D114 来历 | 不写；总用没读过的话；总用读过的话；读过时 `page`、`short`、`agent` 各自不醒目；`member` 也醒目；没读过时 `internal`、不认识的不醒目；全都醒目；不认识的算智能体的；列表里的也算；醒目的不画出来 | `"member"`、`"page"`、`"nobody"`、`["member"]` 等 12 行的表 |
| D114 每个值自己的 | 多选共用一个；全用第一个字段的；不看 `sends` 的来历；总用 `sends` 的来历 | `every value of several has its own`；`the origin is the one of its own line`；`what is sent in the place of the value stands in internal data…` |
| D114 勾选框 | 读过也不写；没读过也写；发出内部数据也不写 | `a tick has no value to have an origin…`；最后一处是上一行的第三个 |
| D114 几项请当心 | 不数；按值数 | `"internal"` 等 13 个；`every value of several has its own` |
| D115 文字 | 不转义；值不过 `visible`；不分行；空行不收；只有空白的行算空行；CR 不算换行 | `what is not seen or turns the direction…`；`line for line…`；`a line of blanks is not an empty one…` |
| D115 冒充 | "（空 N 行）"放进 `<bdi>`；名字没有 `<bdi>`；引号放进 `<bdi>`；名字里的引号不转义；只转义卡片用的两个；没有虚线；没有竖线；`sends` 没有虚线；值没有竖线 | `line for line…`；`every string of the page has a bdi of its own…`；`a name cannot close the quotes…`；`and where it ends is seen…` |
| D116 要说的话 | 没有警告；总有警告；警告在主机名下面；不说重复；不说结果不明；固定的话少一句 | `a run that has read internal data: the warning, first`；`one that has not…`；`the same content once more today…`；`what 允许 means…` |
| D116 按钮的说明 | 没有；少警告；少重复；少主机名；少几项 | 同上的前三个 |
| D117 缺了 | 没有 `internalDataRead` 算没读过；`0`、`null` 算没读过；中断覆盖请求；不读中断 | `whether internal data was read…`；`from the interrupt alone…`；第三处还有 `browseCard.test.tsx` 的 |

**在真实浏览器里看过**：`conversation-gallery.mjs` 多五组（`form-*`），两套主题、1280 与 390 两种宽度；它对卡片里每一行文字的度量现在也管这张卡片（折叠着的除外，`form-long` 把它展开了）。看图时改了两处：留空的名字连着写成一行时，名字里带引号的那一个读起来像卡片的话，于是有了 D115 的转义与虚线；值与名字、来历在中文里字形一样，于是值的左边有竖线。另外在 Chromium 里核对过"允许"按钮算出来的说明、Tab 的次序（展开、允许、拒绝）与焦点框，倒计时每秒重画时展开的那一栏不会合上。

## 57. D123：缺了一个较早的迁移，`migrate` 就拒绝，并说出是哪个（第 35 批，2026-12-25；设计在平台仓库 `docs/adr/leftovers-3-design.md` 第 3 节）

`Migrate` 只看 `max(version)`，从最新的那个之后接着跑：库里先有了 0011，后来才发出来的 0010 就永远不会跑，也没有谁说。到今天为止没有发生过：文件都是按编号的次序加进来的。没有迁移，没有新依赖，契约不变。

| # | 决策 | 理由 |
|---|---|---|
| D123 | **拿到锁、有了 `schema_migrations` 之后，跑任何迁移之前，把库里已有的编号与内嵌的比。** 内嵌的里面有编号小于库里最大的、库里却没有的，就返回错误，写明是哪几个文件（`migrations missing from the database although later ones ran: 0006_run_sources.sql (nothing was applied)`），什么都不跑。库里有、程序不认识的编号（旧程序对新库）照旧不管 | 不自动补跑：后面的迁移可能已经改了它要改的东西，由人决定 |

**知道并接受的**：服务启动时的检查没有动，仍只比最大的编号：已经缺了一个的库，服务照常启动，只有 `migrate` 会说。

**红与拿掉实验**：单元测试 `TestMissingMigrationsAreTheOnesBelowTheNewestThatRan`（比较的函数逐种情形）先在一个总是返回空的函数上红过；集成测试 `TestMigrateRefusesADatabaseWithoutAnEarlierMigrationAndRunsNothing`（PostgreSQL：删掉 0006 的那一行，再删掉最新的那一行，使它也等着跑；两次都按名字拒绝，表里的行没有变）先在改之前的 `Migrate` 上红过。`TestTheEmbeddedMigrationsAreNumberedFromOneWithoutAGap`（内嵌的编号从 1 起连续、不重复，所以漏发一个文件时 CI 就红）本来就绿，是护栏。逐个拿掉，都红：

| 拿掉 | 红的测试 |
|---|---|
| 调用；检查放到等着跑的迁移之后 | `TestMigrateRefusesADatabaseWithoutAnEarlierMigrationAndRunsNothing` |
| 函数总是返回空；等着跑的也算缺 | `TestMissingMigrationsAreTheOnesBelowTheNewestThatRan`、`TestMigrateRefusesADatabaseWithoutAnEarlierMigrationAndRunsNothing` |
| 少一个迁移文件；两个文件用同一个编号 | `TestTheEmbeddedMigrationsAreNumberedFromOneWithoutAGap` |

## 58. D124：zod 那条通告的退路不是 0.17.2（2026-12-25）

| # | 决定 | 理由 |
|---|---|---|
| D124 | **不升到 `@a2ui/react` 0.17.2；放行那一条留着，等上游第一个真的在 zod 4（4.6.6 以上）上构建和测试的版本，满两周再升。** D48 写的退路作废。也不用 `overrides` 强装 zod 4，不把 `zod` 指到 zod 4 包里的 `zod/v3`。放行的日期由 2027-01-19 延到 **2027-04-19**（负责人 2026-12-27 决定，依据是下面的实测）；到期前上游仍没有这样的版本，就再看一次 | 上游 2026-12-22 的 0.17.2 是误发的：包声明 `zod ^4.6.6`，自己却在 3.25.76 上构建和测试，`web_core` 还读 zod 3 的内部结构；装上之后数据绑定显示成 `[object Object]`。0.17.3（12-24）退回 `^3.25.76`（上游 #4941、#4942、#4975）。支持 zod 4 的改动（#4884）还没有合并。`zod/v3` 在 4.6.7 里没有修，换过去只是让 `npm audit` 不报（上游 #4192 的讨论） |

**这条通告对我们还剩多少**（2026-12-25 在 Node 24 里用 0.16.1 与 zod 3.25.76 实测，`processMessages` 一次）：

| 输入 | 我们自己的检查（在 zod 之前） | zod 花的 |
|---|---|---|
| 放行的最大的界面：64 个节点、1000 行、224 KiB | 通过 | 6 毫秒，6 MB |
| 256 KiB、13 万个错的子项 | 拒绝，不到 zod | 假如到了：0.2 秒，58 MB |
| 256 KiB、8.6 万个错的组件 | 拒绝，不到 zod | 假如到了：0.7 秒，391 MB |

所以会耗尽内存的那种输入到不了 zod；检查漏了的话，256 KiB 的上限也把它压在一个标签页里不到一秒。

## 59. D125–D128：智能体向成员提问（第 36 批，2026-12-27；设计在平台仓库 `docs/adr/member-questions-design.md` 第二版第 6 节，接口以它的第 3 节为准；idp-host 的一半是它的 D431–D434，契约 idp.telos.host 1.27.0）

智能体缺一个只有成员知道的信息时，用 `member__ask` 停下来问：一次至多 4 题，单选、多选、文字、数字、日期。Workspace 显示卡片、转发回答、在收件箱里说运行在等回答。问题是智能体写的，它读过的网页可能已经说动它来套密码，所以问题只当文字，卡片自己说明是谁写的；回答不是确认，两者各走各的接口。没有迁移，没有新依赖；契约 `idp.telos.workspace` 1.10.0，只做新增。

| # | 决策 | 理由 |
|---|---|---|
| D125 | **`POST /v1/workspaces/{ws}/runs/{run}/tool-calls/{call}/answer`，与 `decide` 同一套 `relayed` 检查**：只有发起这次运行的成员，经他自己的工作空间与令牌。体严格读：`answers`、`reply`、`skip` 恰好一个；1 到 4 个回答，`selected` 是 0 到 7、不重复，文字至多 1,000 个字符，`reply` 至多 4,000 个且不能是空白，`skip` 只能是 `true`，没有 NUL，必须是 UTF-8；超出的 422 `INVALID`，多一个键 400，拒绝的话里不重复成员写的。**检查过的是什么，发出去的就是什么**（重新编码，同 D54、D120）。回答合不合题（题型、题数、必答、合计 16 KiB）由 idp-host 判断，题在它那里。`{call}` 不像编号的 404，不拼进地址。日志记运行、调用、哪一种形式、多少个字符，不记内容 | `call_1%2Fdecide` 拼进地址就成了另一条路由。应用走不到这里：桥的方法是一张写死的表，应用令牌不是成员的令牌 |
| D126 | **`QuestionCard`**：每题一个 `fieldset`，选项的说明在它下面，"其他（自己写）"选中才有输入框，选择题以外的题标着它自己的题目。按"回答"时指出每一处没答好的，焦点到第一处；没答好就不发。**智能体写的每一段都过 `Written`**（不显示的字符写出来，没有链接、没有 Markdown），卡片固定写"问题是智能体写的。不要在这里填密码、验证码、银行卡或证件号码。"倒计时与确认卡片共用一个 `useLeft`。发送失败时填过的留着；409 时从最后一个事件起重读这次运行，页面显示服务器的状态。**答过之后是问答的摘要，现场与历史同一个样子**，从调用的参数与结果重建；参数照接口逐项核对，不合的退回普通的工具卡。运行结束而没有回答的是"未回答"；历史里工具消息带 `error` 的提问是"不允许"。显示的问题取自事件，不取流式的参数 | 有一处对不上时，成员答的就可能不是 idp-host 问的。卡片的代码按需加载（见下面的主包）；加载不了时说"请刷新页面，或直接在下面打字回答"，输入框照样能答 |
| D127 | **恰好一个提问在等、没有确认在等时，输入框发出去的是 `reply`**：按钮写"回答"，提示"直接打字也可以回答"。有确认在等时照旧是"插话"（D121）；两个调用各问各的时候也照旧，不猜是哪一个。没送到或者答 409 时字留在框里 | 旁边有确认时，成员会以为那句话同意了确认 |
| D128 | **收件箱用现有的后缀 ` — waiting for input`，只换摘要**：一句固定的英文，几个问题、什么时候过期（事项的到期时间也是它），问题的内容不写。页面写"智能体问了你 N 个问题，等你回答"。与确认同时有时写"等待确认"，时间也是确认的。`question.answered` 与提问自己的那条 `TOOL_CALL_RESULT` 不算"运行继续了"；别的结果照旧算。`recover.go` 的过期判断认得这个后缀 | 旧版本不认识的后缀，它从此不再写这个事项，滚动升级时就永远停在那里。idp-host 在写下回答的同时写下结果，这时旁边的确认还在等 |

**设计没说、这里定的**：转发的体重新编码，不是原样的字节；`decide` 之后还有提问在等时，页面也不再显示"运行中"（以前任何决定都算继续了）；卡片右上角的字依次是"等你回答、已回答、没有回答、已过期、未回答"；说给运行、还没送达的话，在提问等着时写"等你回答上面的问题后送达"；同一个回答网络断了可以再按，idp-host 认得相同的重发。

**知道并接受的**：
- 收件箱的标签仍是"等待输入"：后缀分不出是不是提问，正文说得出。
- 与确认同时等、先处理了确认的，事项在运行继续之前仍写"等待确认"，与两个确认里先处理了一个时一样。
- 可以不答的单选题，选了就不能取消，只能改选；"不回答，让它自己决定"是整张卡片的。
- 看不懂的参数退回普通的工具卡，那时成员要展开"参数"才看得到 JSON，只能在输入框里回答。
- 主包：卡片放在里面是 131028 字节（gzip），超过上限 2808；按需加载后是 128875，仍超 655，因为改动之前只剩 365。卡片以外的 1020 字节（事件、转发、输入框、收件箱的字）照先例记进 `size-baseline.json`；卡片自己 3059 字节，第一次出现提问时才取。样式表大了 144 字节，在允许的范围之内。
- 钉住的 idp.telos.host 仍是 1.25.0：1.27.0 还没有发布。测试里的替身照设计第 3 节写。

**升级与回滚**：**先升本服务，再升 idp-host**，idp-host 全部换完才批准带 `askMember` 的发布。旧的页面遇到提问只说"等一个这里给不了的输入"，不会误确认，成员也答不了，运行等到过期后自己继续。回滚时先把发布换回去、等用它的运行都结束，再换 idp-host，最后换本服务。

**红与拿掉实验**：测试先写。`decodeAnswer` 的用例在一个只解 JSON 的桩上红 20 个；`TestAMemberAnswersTheQuestionsOfTheirRun` 与由契约生成的上限用例在一个直接转发的桩上红过；`internal/runs` 的三个事项、过期、旁边有确认的四种情形在旧代码上红过。下面 95 处都真的做过（临时副本里改一处、跑测试、改回来），都有用例红。第一遍有两处是绿的：体的总长不限（用例里的长文字先撞上了别的上限，换成一段空白），被拒的提问也用卡片（补了"结果还没到时"的用例）。

| 控制 | 去掉什么 | 红的用例 |
|---|---|---|
| D125 体（17 处） | 总长不限；别的键也行；两种形式、没有形式也行；`skip: false`；空白的、超长的、按字节数的 `reply`；NUL；不是 UTF-8；0 个、5 个回答；选项 -1、8、重复；超长的文字 | `TestAnAnswerToAQuestionIsReadStrictly` |
| D125 转发（7 处） | 不查 `{call}`；不查是谁的运行；别的角色也行；发到 `decide`；日志里有回答、有 `reply`；被拒绝也记"已回答" | `TestAMemberAnswersTheQuestionsOfTheirRun` |
| D125 应用（2 处） | 桥多一个方法；壳多一个处理函数 | `has nothing by which an app could answer a question, decide a call or speak to a run` |
| D126 事件（9 处） | 不读中断里的提问；中断盖掉已经答过的；显示流式的参数；答完一个就算继续；同一个回答算两次；运行结束了还在问；不读 `error`；每个工具都读；过期写成已回答 | `a question among the events of a run`、`a question in the history of a thread` 两组 |
| D126 逐项核对（15 处） | 多的键；0 题、5 题；别的题型；选项该有没有、不该有却有；`optional` 不是布尔；1 个、9 个选项；三处长度；重名；空白的字；回答的个数不对；不认识的结局 | `the questions are read to the letter` 一组 |
| D126 填写（5 处） | 数字不查；"其他"可以空着；必答可以不答；可以不答的要答；离开"其他"之后它的字还发 | `an answer is checked before it goes…`、`points at what is not answered…`、`asks for words only where 其他 is chosen…` |
| D126 卡片（15 处） | 不写出看不见的字符；当标记画；没有固定的那句话；能按两次；过了时间还能按；失败不说；失败清空；重画清空；焦点不动；没答好也发；不说哪一题；看不懂的不显示；结果看不懂也有卡片；未回答写成已回答；时钟不走 | `the card that asks (D126)`、`the questions of a conversation that is opened again` 两组 |
| D126 页面（9 处） | 409 不重读；409 当一般的失败；加载不了就坏掉；自己的回答不先显示；删掉的会话当失败；被拒的也有卡片；别的工具也算提问；仍说"给不了的输入"；仍说"等待你的决定" | 同上两组，`the card's code cannot be loaded`，`formCard.test.tsx` 一个 |
| D126 样式 | 选项的说明用边框的颜色 | `contrast of the card that asks (D106, D126)` |
| D127（5 处） | 旁边有确认也算回答；两个提问挑一个；失败清空；从不回答；等着的话照旧写 | `the box answers too (D127)` 一组 |
| D128（10 处） | `question.answered`、提问的结果算继续；什么结果都不算；过期不看这个后缀；提问排在确认前面；问题写进事项；没有到期时间；用最早的那个时间；换一个新后缀；页面不认得那句话 | `TestTheItemOfEveryStateIsTheOneInTheFile`、`TestAnAnswerBesideAConfirmationLeavesTheItemWaiting`、`TestARunThatWaitsForItsMemberSaysSo`、`runItem.test.tsx` |

**在真实浏览器里看过**：`conversation-gallery.mjs` 多十组（`ask*`），两套主题、1280 与 390 两种宽度；它对"每一行文字都在卡片之内"的度量现在也管这张卡片。看图时改了三处：卡片标题一行的宽度没有把内边距算进去，右上角的字被切掉一截；摘要里回答与题目隔得太开；普通的工具卡在等回答时标签没有颜色。

## 60. D129–D132：到点自己跑的智能体（第 37 批，2026-12-31；设计在平台仓库 `docs/adr/scheduled-runs-design.md`，以它的第 2.2、4–8 节为准；idp-host 的一半是它的 D435、D436，契约 idp.telos.host 1.28.0）

成员定下"每个工作日 9 点问一次昨天的订单"，到点由本服务以他本人的身份启动运行，人不在场也行；结果进收件箱，每次是一个能打开的新对话。迁移 0012（四张表），没有新依赖；契约 `idp.telos.workspace` 1.11.0，只做新增。开关 `IDP_WORKSPACE_SCHEDULES`，缺省关。这一节是接口，页面在第 61 节（D133）。

| # | 决策 | 理由 |
|---|---|---|
| D129 | **离线授权，一个成员一份**（`schedule_members`）：自己的机密客户端 `idp-workspace-schedules`、授权码加 PKCE S256、必须同意、`offline_access`。state 只存哈希，10 分钟、用一次、只认发起的那个人；换到的令牌验签之后，租户、名字、`sub` 三样都要等于正在请求的成员，不等就丢掉，答 409，不去撤销。刷新令牌用单独的密钥封存（AES-256-GCM，附加数据是租户、用途、成员），可以带上一把旧密钥轮换。**刷新不在数据库锁里**：取带随机标记的租约（16 秒）→ 问身份提供方（10 秒）→ 比较后写入。每份至少 7 天刷新一次；自己的期限 90 天，提前 7 天提醒。收回时先置 `revoking`（从此不再用来刷新），撤销端点接受了才删掉封存的内容，不成就退避重试 | 人不在场时没有会话令牌可用。交换、刷新都得是标准 OIDC 的东西。不匹配的不撤：共用电脑时那可能是另一个人正在用的会话 |
| D130 | **规则不是 cron**：每周的某几天，或每月 1–28 日、最后一天；一天 1 到 4 个时刻，至少隔 60 分钟；IANA 时区，时区数据编进程序。夏令时自己算：跳过的时刻在跳过之后的那一刻触发，重复的只触发第一次。**上限在数据库的锁里数**：成员的那一行锁住建、恢复、现在跑一次；租户的建议锁加成员行锁住启动。每人 10 条启用中的（连暂停的共 100 条）、每人每天 24 次、每租户每天 200 次、同时在跑每人 2 个、每租户 5 个。管理员按人暂停，不按任务 | `time.Date` 对不存在与重复的时刻不作保证。按任务暂停，删了重建就绕过去了 |
| D131 | **工人在每个副本里，靠库里的租约分工**：到点的那一刻与下一次的时间在一个事务里写；一次触发的运行号与对话号由触发的 id 推出，每次写都带租约的随机标记。启动时全部重查：是否被暂停、被抹除、还是不是成员、**真的刷新一次**、业务角色、应用与发布、输入；重试先问 idp-host 有没有这个运行，有就接着记，没有才再发。**`action_invocations` 与触发变成 `running` 在同一个事务**，只在 idp-host 真的有了运行之后写。跟随用自己的 `Watch`：断流不是结论，从最后一个事件接着读，直到运行的截止时间再加 3 分钟；接手的人先问状态。运行的凭据在启动之后立刻续一次，此后过半就续，每次先重查；不许继续的就取消。连着三次运行自己失败就暂停；平台的原因不算 | 手动运行的跟随在断流时写"结果不明"，由成员下次来时恢复；没有人在场时没有"下次来"。先记后发会留下没有运行的记录，先发后记而没有固定的编号会跑两遍 |
| D132 | **清单的动作多一个 `schedulable`**：只有 `host.run`、并且不填文件也能调用的动作能写。没写就是不可以；换了发布之后不再可以的，任务暂停并说明 | 发布这个动作的人才知道它没人看着时跑合不合适。文件比任务先过期 |

**设计没说、这里定的**：
- 从 `invoke` 里抽出来共用的是 `internal/actions`（应用装着没有、发布撤了没有、动作有没有、角色够不够、输入合不合），手动调用、界面刷新、定时三处用同一份；`invoke` 的答案不变。
- 不是工作空间成员的管理员不能在那里建任务（403）：任务以成员在工作空间里的角色跑，他没有。
- **被拒绝不等于结束了**（验收路径 Z1 查出来的，2026-12-31）：账号停用、角色收走时 Keycloak 答 `invalid_grant`，离线会话却还在，账号启用、角色给回之后又能刷新（26.8.2 实测）。原来被拒就把封存的内容删掉，之后谁也收不回它，抹除也会报完成。现在被拒的也进撤销清单；会话已经没了的，撤销端点答 200，清单不会卡住（账号停用、角色收走、撤回同意、全部登出、账号删除五种都量过）。换来别人的令牌的那一份也收回：它是自己封存的，不会是别人正在用的。`TestAGrantThatIsRefusedAndOneThatCannotBeAsked`、`TestTheErasureOfAMemberWhoseGrantWasRefused` 先红后绿。
- "停止"在接口里就去撤销一次，成了立刻是 `none`；不成才留 `revoking` 给工人。
- "现在跑一次"对暂停的任务也行，但要有有效的授权；它占当天的次数。
- idp-host 的回答怎样算：429 等位置，一小时后算 `skipped/busy`；5xx、没有回答、401、408 重试，一小时后 `failed/unavailable`；403 `DELEGATION_REFUSED` 重试（身份提供方不通时它也这样说），之后 `failed/refused`，不计入连续失败；404、410、422 立刻 `failed/refused`，不计入；别的 4xx 立刻失败并计入。续凭据时 503、没有回答、403 都是 20 秒后再试，不当作授权被收回；`expiresAt` 为 null 就不再续，但每 5 分钟仍重查一次；409 `RUN_ENDED` 与 404 停止续；409 `CONFLICT` 停止续并记日志。
- 身份提供方不通、超过了凭据的寿命而失败的运行记 `failed/unavailable`，不计入。
- 触发多出几个代码：`forbidden`、`invalid_input`、`failures`、`lost`、`erased`、`cancelled`、`deleted`、`paused`、`refused`。收件箱里的话是固定的英文，在 `workspace.ScheduleSentence`；任务的名字只出现在标题里。
- `Idempotency-Key` 只存哈希。结束了 30 天的触发由工人删掉。
- 开关关着而设置都在时，抹除仍能撤销授权；设置也没有时，还有授权的那个人的抹除失败并说明原因，不会把没撤的授权删掉了事。
- 抹除多一个域 `schedules`，批准的那一刻就停用授权、暂停任务、结束触发并给它们的运行号写墓碑；正在启动它的工人发现租约没了，就去取消那个运行。

**知道并接受的**：
- 告警 `IdpWorkspaceSchedulesLate` 也会为"没有位置"而响：一个成员的两个运行都停在等确认，第三个就等着，至多一小时。说明里写了怎样分辨。
- 开关是启动时读的。关掉之后，在跑的运行在凭据到期时结束，触发要到再打开时才写下结局。
- 身份提供方开着刷新令牌轮换时，刷新与"停止"正好撞在一起，换到的新令牌会被丢掉，撤销的是旧的那一个。撤旧的会不会连新的一起结束，看身份提供方。
- 旧授权的撤销还在路上时，在同一个会话里重新同意，那次撤销可能把新的也结束掉；下一次刷新会发现，请成员重来。
- 抹除批准时正在建的运行由丢了租约的工人取消，取消不了就在凭据到期时结束。
- 钉住的 idp.telos.host 仍是 1.25.0：1.28.0 还没有登记。替身照 idp-host 那一半的实际回答写。
- 与已离开的人有关的字：别人的任务名字与要做的事里提到被抹除的人，不搜也不改，同收件箱别人的正文一样。

**升级与回滚**：先 idp-host（1.28.0），再本服务与迁移 0012，最后开开关。回滚**先关开关**，等在途的定时运行结束，再退 idp-host（旧的对 `idp.host/unattended` 答 422）。本服务迁移之后旧程序起不来（要求版本相等），不退版本，关开关就是停用。身份提供方的离线闲置上限必须明显大于 7 天。步骤与每个设置在 `deploy/kubernetes/README.md`。

**跑出来的一处毛病**：运行正好在续凭据的时候结束，取刷新租约的那条提交可能已经成了而没人等到回答，租约就空占着 16 秒，这个成员别的任务都等它。改成取租约、刷新、写回都不随调用者离开而中断（`TestACallerWhoLeavesKeepsNoLease` 先红后绿）。契约上限的用例还查出改任务时 `"input": null` 被当作没给，现在是 422。

**红与拿掉实验**：只有规则的用例先在空壳上跑红过；封存与令牌端点的用例先写，没有单独跑红；授权、工人、跟随、接口和抹除的用例是和代码一起写或在代码之后写的。所以这一批靠下面的实验证明用例看得见：138 处都真的做过（临时副本里改一处、跑测试、改回来），都有用例为它自己的原因红。有 26 处先是绿的（其中 3 处藏在一个偶尔失败的用例后面，修好它才看出来），每一处都补了用例，或者认清了是两道检查、两道一起去掉：名字不比较、换来的令牌不验签、停了的还能刷新、预约与结束与事项不看标记、被拒之后不再问 idp-host、同一刻的两次触发、错过的与躺了一小时的、在跑时再跑一次、按人暂停或暂停发生在启动途中、等着同意的任务在按人暂停时恢复、身份提供方答 503、到期的提醒与只提醒一次、没标 `schedulable` 的动作、抹除不看还剩没剩、连暂停的一共 100 条、租户的位置与租户的锁、占着租约离开、缺密钥与缺端点时说的话。补用例时又查出一处毛病：到点的那一刻已经有一次结束了的触发时，"现在跑一次"会让请求崩掉，现在是 409 `SCHEDULE_RUNNING`（`TestAMomentHasOneFiring` 先红后绿）。

| 控制 | 去掉什么 | 红的用例 |
|---|---|---|
| D129 是谁的同意（12 处） | 租户、名字、`sub` 各不比较，都不比较；别人的 state；用两次；过期的；别的签发方；不验签；没有离线授权也收；不匹配的去撤销；不送校验码 | `TestAGrantIsNotTakenFromOrForAnotherPerson`、`TestAConsentThatBringsNoOfflineGrantIsNotTaken` |
| D129 封存与收回（10 处） | 不绑成员、租户、用途；存明文；旧密钥打不开、不换新的封；没撤就删；撤不成当撤了、不再试；停了还能刷新 | `TestASealedGrantOpensOnlyWhereItBelongs`、`TestTheGrantKeyIsReplaced`、`TestADatabaseWithoutTheKeyGivesNothing` |
| D129 刷新（8 处） | 换来的不存；不看标记就写、就停用；两个同时刷新；503 当拒绝；换来别人的令牌也用；换来的不验签；调用者走了还占着租约 | `TestTheIdentityProviderRotatesTheRefreshToken`、`TestARefreshThatWasOvertakenWritesNothing`、`TestAGrantThatIsRefusedAndOneThatCannotBeAsked`、`TestACallerWhoLeavesKeepsNoLease` |
| D129 期限（7 处） | 不保活；没有自己的期限；不提醒、每次都提醒；同一会话的也撤；旧会话的不撤；同意之后不恢复 | `TestAGrantIsKeptAliveAndEndsInTime`、`TestAMemberIsToldBeforeTheirConsentEnds`、`TestAConsentIsGivenAgain` |
| D129 设置（8 处） | 没有密钥、密码、交换、公开地址、端点也启动；范围里没有 `offline_access`；没有上限的期限；关着却因为缺设置起不来 | `TestSettings` |
| D130 规则（4 处） | 不管夏令时；月末；间隔；时区不核对 | `TestWhenAScheduleIsDue`、`TestContractAndGoAgreeOnARule` |
| D130 上限（18 处） | 每日、每租户每日、启用中的、一共的、同时在跑（成员、租户、同一个任务）；租户的锁；现在跑一次不看次数、不看还在跑；按人暂停时能建、能恢复、能跑、能启动、能继续；暂停了还启动；失败不暂停、成功不清零 | `TestHowMany…` 三个、`TestThePlacesOfTheOrganization`、`TestRunsThatWaitHoldTheirPlaces`、`TestAScheduleIsRunByHand`、`TestWhatChangesWhileAStartIsUnderWay`、`TestThreeFailuresPauseASchedule` |
| D131 启动前重查（9 处） | 不真的刷新；不问成员、业务角色、动作的角色、发布、应用、可不可以定时、输入；被拒不暂停 | `TestNothingIsSentForSomebodyWhoMayNot`、`TestARunThatMayNotGoOn` |
| D131 恰好一个运行（16 处） | 没有租约；四种写不看标记；租约不续；每次新的运行号、对话号；重试之前、被拒之后不问；位置不留；不写记录；同一刻两次触发（两处）；换成现在的发布；做的事改了字 | `TestAStartThatIsTakenOver`、`TestNothingIsWrittenWithoutTheMark`、`TestAFollowerThatLostItsRunStops`、`TestARunIsFollowedByAnotherReplica`、`TestAScheduleRuns`、`TestAMomentHasOneFiring` |
| D131 错过与故障（7 处） | 错过的都补；晚了也跑；躺了一小时也跑；idp-host 不在就结束；`DELEGATION_REFUSED` 当定论；停机算任务的失败；不说没人在场 | `TestAfterThreeDaysAway`、`TestAFiringThatLayThereForAnHour`、`TestWhatIdpHostAnswersToAStart`、`TestARunsCredentialIsRenewed` |
| D131 续凭据（7 处） | 不续；不重查；503 就不续了；null 还问；不取消；到期才续；客户端等得太短 | `TestARunsCredentialIsRenewed`、`TestARunIsLookedUpToppedUpAndCancelled` |
| D131 跟随（6 处） | 断流当结束；从头读；用一半的事件下结论；接手时在等的不写；令牌不换新；读到哪里不记 | `internal/runs/watch_test.go` 五个、`TestARunIsFollowedByAnotherReplica` |
| D131 收件箱（4 处） | 每次失败一条；成功不关；没读的结果也收；读过的不收 | `TestTheInboxOfFailures`、`TestOlderResultsGoWhenTheyWereRead` |
| D132（4 处） | 决定与 webhook 也能标；要文件的也能标；输入里有文件；没标的也收 | `TestAManifestThatSaysSchedulable`、`TestAScheduleThatIsRefused` |
| 接口（10 处） | 看、改别人的任务；不是成员；管理员的两条谁都行；同一个键两个请求；被抹除的人；不看版本；关着也有回调页；输入里有 NUL | `TestSchedulesOverHTTP`、`TestWhatAnAdministratorSeesAndDoes`、`TestSchedulesAreOffWithoutASetting`、`TestANulInAStoredTextIsRefused` |
| 抹除（8 处） | 授权不停用；触发继续；没有墓碑；不撤销；没有设置也算完成；不看还剩没剩；少删一张表；在跑的不取消 | `TestTheErasureOfAMemberWithSchedules`、`TestAnErasureThatCannotRevoke` |

## 61. D133：定时任务的页面（第 37 批，2026-12-31；接口是第 60 节，设计在平台仓库 `docs/adr/scheduled-runs-design.md`）

壳里多一页"定时任务"，只在 `GET /v1/me` 说 `schedules: true` 时有。没有新依赖，接口没有改。

| # | 决策 | 理由 |
|---|---|---|
| D133 | **页面只说服务说的，自己不下结论**：每次改动之后、有任务在跑时、授权正在收回时，都重新读列表；比已显示的更早问出去的回答丢掉。**同意只在成员自己登录之后完成，只完成一次**；身份提供方带回来的参数一到就从地址栏拿掉，只在内存里。**到点的时间在浏览器里按任务的时区算**，规则与 `internal/workspace/schedulerule.go` 相同。**收件箱里固定的英文只有一张对照表**（`apps/web/src/scheduleItems.ts`），用例从 Go 源码里读出每一句来对。除了入口、地址和发起页的按钮，都在打开时才加载 | 人不在场时发生的事，页面不可能知道。授权码与 state 是秘密。预览的时间说错比不说更坏。英文是接口，脚本也在读，所以不改它。首屏的包只剩几百字节 |

**这里定的**：
- **同意的回来**：`/schedules/callback` 的查询串在第一次渲染时就拿掉。存下来的只有"有一次同意回来过"的时间（`sessionStorage`，10 分钟，不含授权码与 state）：当时没登录的人登录之后看到"请再来一次"，而不是什么都没有。会话过期（401）不算用掉，换了令牌再试。别的失败之后再读一次授权的状态：在另一个标签页里已经完成的，说"现在是有效的，不用再做什么"。
- **去身份提供方的地址**要先过 `isAuthorizationUrl`（与"已连接的服务"同一个），不过就不去。
- **问多勤**：有东西在跑时 3 秒后问，之后越来越慢，最慢 20 秒；页面看不见时不问，再看见时马上问；都结束了就停。没有东西在跑时，等到下一个任务到点再问。
- **现在运行**的 `Idempotency-Key` 在没有回答时留着，下一次按用同一个；有了回答（包括拒绝）就换。新建任务的键是一张表单一个。
- **编辑**只送改了的几项，带 `If-Match`；别处改过就不覆盖，请成员重新读取。因为动作改了而暂停的任务，填好之后一起恢复；被管理员暂停时不送状态（服务会整个拒绝）。应用已经不在的任务，只能改名字和时间。
- **不认识的代码**一律说一句中性的话，代码和服务的英文不显示。管理员看到的表里没有任务的名字和内容，服务也不给。
- 任务的动作只列发起页会给这个人的那些，再去掉不能定时的和必须交文件的；可选的文件字段不显示，并说明。

**知道并接受的**：
- 登录跳转会把同意带回来的参数丢掉，那个人要重新同意一次：不为省这一步把授权码存进浏览器。
- 到期提醒里的日子是服务按 UTC 写的，与页面上按浏览器算的可能差一天；收件箱里写明"UTC"。
- 收件箱里旧事项的按钮可能指向已删除的任务，页面说"没有找到这个任务"。
- `scheduleItems.ts` 加载不了时（部署之后没刷新的标签页），事项按服务写的英文显示。

**大小**：主包多 1435 字节（gzip），基线改为 127603，原因写在 `size-baseline.json`；按需加载的是页面 8788、管理员那段 1651、两处共用的字与时间 4676、收件箱的对照表 1413。

**拿掉实验**：用例是和代码一起写或在代码之后写的，没有单独跑红。70 处检查各拿掉一次（临时副本里改一处、跑相关的用例、改回来；每份副本先原样跑一遍，是绿的才算），都有用例红。有 3 处先是绿的，补了用例：页面打开时就看不见或回答还在路上时变得看不见；回答之前送两次；没有这个功能时发起页的按钮（一起补了收件箱的）。

| 控制 | 去掉什么 | 红的用例（`apps/web/test`） |
|---|---|---|
| 同意（10 处） | 不查地址；参数留在地址栏；完成两次；没登录就完成；401 当用掉；把参数存下来；登录走开了不说；标记不清；失败后不看授权；没有功能也完成 | `ScheduleConsent.test.tsx`、`schedulePath.test.ts` |
| 有没有这个功能（7 处） | 入口、页面、发起页的按钮、收件箱的按钮、管理页的一段总是有；旧地址不回收件箱；地址里的 id 不查 | `Schedules.test.tsx`、`AdminSchedules.test.tsx`、`schedulePath.test.ts` |
| 送出去的（6 处） | 没有 `If-Match`；新建、现在运行没有键；每次按都换键；没有回答也换键；被拒之后还用旧键 | `ScheduleForm.test.tsx`、`Schedules.test.tsx` |
| 按钮（7 处） | 跑不了也送；被管理员暂停时能恢复、能新建；删除、停止授权、暂停成员不先问；成员名不编码就放进路径 | `Schedules.test.tsx`、`AdminSchedules.test.tsx` |
| 重新读（10 处） | 旧回答盖掉新的；都结束了还问；看不见还问（两处）；不变慢；再看见不马上问；离开了还问；跑完不说；记录不更新；删掉的对话还有链接 | `Schedules.test.tsx` |
| 表单（19 处） | 没有角色的、不能定时的、要文件的动作也列；显示文件字段；动作、名字、长度（按字数）、Schema 的上下限、日子、间隔不查；送两次（两处）；盖掉别处的改动；已经建成的再建；填好不恢复；被暂停时送状态；应用不在时送内容；没改的也送 | `ScheduleForm.test.tsx`、`scheduleInbox.test.tsx`、`scheduleTime.test.ts` |
| 时间（4 处） | 夏令时按错的偏移；不按任务的时区写；不说浏览器的时间；午夜写成 24:00 | `scheduleTime.test.ts`、`Schedules.test.tsx` |
| 字（6 处） | 显示不认识的代码；不认识的原因取到对象自带的属性；少一句对照；别的服务的事项也当定时任务；加载之前显示英文；当 Markdown 排版 | `scheduleWords.test.ts`、`scheduleItems.test.ts`、`scheduleInbox.test.tsx` |
| 从发起页带来的（1 处） | 表单再次出现 | `scheduleInbox.test.tsx` |
