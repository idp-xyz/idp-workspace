# idp-workspace

IDP TELOS 的企业工作入口（Workspace）：工作空间与成员、应用注册与安装、工作收件箱、工作上下文、动作契约与应用桥。设计与决策见 [`docs/adr/ADR-0001-workspace-design.md`](docs/adr/ADR-0001-workspace-design.md)。

状态：**M1–M3 完成并实测**（ADR 第 3、5–10 节）。Workspace 只持有它自己的东西——工作空间、应用发布与安装、收件箱事项（作为视图）、成员的标记与工作上下文、动作调用记录；审批、运行与任务的状态由 idp-eer、idp-host 与应用自己持有。

- **应用注册**：清单 `idp.workspace.app/v1`（H5 入口、桥能力、动作契约、配置 Schema），发布不可变（摘要 = 规范化 JSON 的 sha256），可撤销。
- **安装**：每个工作空间每个应用一份，配置按清单的 Schema 校验，`revision` + If-Match。
- **收件箱**：生产者（`ws-producer`）按 `(producer, externalRef)` 幂等放入、只有生产者能结束；成员按主体或工作空间角色看到，自己的已读 / 归档标记互不影响。
- **运行的网页来源**（D29）：`host.run` 的运行结束后，收件箱里它的事项（`run:<runId>`）列出这次运行读过的网页来源——编号、标题（纯文字）、主机名、读取时间、回答是否引用了它，地址只有 http / https 才是链接（新窗口、`rel="noopener noreferrer"`，完整地址可见）；回答里写了、却不在来源里的编号单独提示。来源取自 idp-host 事件流的 `idp.host/run.sources`（idp-host 契约 1.11.0，先升 HOST），Workspace 逐项再校验后存在事项的 `sources` / `unverifiedCitations`（可选字段，不在摘要文字里）；失败、取消或跟随中断的运行没有来源。
- **运行的知识与网页来源**（D32，idp-host 契约 1.13.0，先升 HOST）：来源列表把 `sources`（网页）与 `knowledgeSources`（知识库）按 HOST 给整个线程的唯一编号 `n` 合成一个列表（引用过的在前，各组按 `n`），回答里的 `[3]` 恰好指一个来源。网页来源的显示不变；知识来源显示标题、文档内的位置（`where`）与来源名，标成"知识库"（网页标成"网页"），**暂时没有链接**——打开文档随知识管理页（KB5）。同一个 `n` 同时出现在两个列表里是 HOST 的错，显示一条标出"编号冲突"的条目，不猜是哪一个。`unverifiedCitations`（没有任何来源，是编造的）照旧提示；新的 `unlistedCitations`（线程里给过、但不在这次运行的列表里，例如上一次运行给的）是更轻的"请核对"提示，两种提示并排出现时有一行说明区别。组件是 `apps/web/src/Sources.tsx` 的 `RunSources`（属性：`sources`、`knowledgeSources`、`unverified`、`unlisted`），不依赖对话页，别的页面可以直接用；每个字符串都当不可信文字（只渲染为文本，去掉控制与双向字符，过长截断）。事项多存两个可选字段 `knowledgeSources` / `unlistedCitations`（迁移 0008，Workspace 逐项再校验）。
- **对话页里的来源与引用标记**（D34）：对话页在每个答案下面显示同一个 `RunSources`——实时的取自事件流的 `idp.host/run.sources`，重建历史时取自 `GET …/threads/{id}/runs` 里每次运行的表示（没有新增请求，收件箱不变）。回答里的 `[n]` 按 idp-host D49 的文法成为小标记：在这次运行的列表里的是链接，名字是来源标题（没有标题则"网页来源"/"知识库来源"），点一下滚到并聚焦列表里的那一条；`unlistedCitations` 里的是虚线的"请核对"，`unverifiedCitations` 里的或哪个列表都没有的是实线的警告，这两种都**不是链接**。`array[3]`（紧贴 ASCII 字母、数字、下划线，列表里没有这个号）、`⟦n⟧`、代码里的 `[n]`、`[1.5]`、`[3 apples]` 保持文字；`文档[3]` 算。没有引用信息的运行（HOST 没做核对）不做标记。全部是 React 元素与文本，没有内联脚本，Markdown 渲染器仍不产生原始 HTML。回答还在写的时候就有标记（D84）：页面在有新编号时读一次这次运行的来源，列出的编号先成为链接，列表写着"尚未核对"；核对的结论（谁被引用、哪个编号没有来源）等运行完成时的来源事件，失败与取消的运行一直是"尚未核对"。
- **动作**：成员调用应用的动作，Workspace 校验成员资格、发布状态、契约角色、事项是否提供该动作、输入 Schema，再转给拥有决定的系统：`host.run`（idp-host 建 AgentRun）、`eer.decision`（idp-eer 对 T2 审批作决定）、`webhook`（HMAC 签名调用应用后端）；每次调用留记录，`Idempotency-Key` 幂等。
- **应用桥**：`packages/bridge`（TypeScript、零依赖）——壳端只接受应用入口源的消息、只执行清单申请的能力；应用端带超时与关联的请求；webhook 签名校验（与 Go 端同一测试向量）。
- **Web 壳**（`apps/web`，React）：工作空间、收件箱（SSE 实时推送）、发起（按动作的输入 Schema 生成表单，发起不依附事项的动作，ADR D19）、应用导航与沙箱 frame、管理员的管理页（工作空间与成员、发布 / 撤销 / 安装应用、审计）；镜像内置并由服务同源提供。`host.run` 的结果自动回到发起者的收件箱。与真实 idp-host 的联调：`HOST=1 bash deploy/e2e.sh`；浏览器冒烟：`BROWSER=1 bash deploy/e2e.sh`。
- **智能体的界面**（D43–D57）：对话里显示 idp-host 发来的 `a2ui-surface` 快照。HOST 说能刷新时（契约 1.21.0，先升 HOST），成员可以按"刷新"用同一张组件图取今天的数据，可以拖或填目标毛利率再"应用"：`POST …/runs/{run}/surface/refresh`，不经过模型，体里只有成员在控件上设的整数；应用已撤回、角色已失去、成员已擦除时拒绝；刷新失败时原界面留着，排序、选中、图表/表格与没应用的值都不丢。旧版 HOST 或参数被钉住时照旧只读。组件图来自模型、数据来自上游工具，都当不可信内容：按 idp-eii 的 `agui.Decode` 逐键读信封、用 idp-eii 自己的 `validateNodes`、按目录的路径类型查数据，三项都过才交给官方渲染器；15 个组件由本仓库实现，字符串只当文字。结构：`apps/web/src/SurfaceBlock.tsx`（主包里只有它）、`src/surface/`（`check.ts`、`format.ts`、`notShown.ts`）、`src/surface/render/`（官方渲染器的适配、组件与它们的样式 `surface.css`，按需加载的代码块）、`src/surface/vendor/`（idp-eii 的逐字节副本，`bash scripts/update-idp-eii.sh ../idp-eii <提交>` 更新）。`apps/web/scripts/`：构建检查与审计步骤，以及画廊 `node apps/web/scripts/surface-gallery.mjs <目录>`（把一组固定界面拍成图片给改样式的人看，CI 不跑，D50–D52）。
- **对话区的排版**（D58–D63）：回答、卡片与输入框排在一栏 48rem 的阅读栏里，界面块最宽 64rem；引用编号是行内的小标签。改样式时用 `node apps/web/scripts/conversation-gallery.mjs <目录>` 把一组固定对话拍成图片来看（明暗两套主题、三种宽度，CI 不跑）。
- **外壳与各页面的样子**（D64–D67）：按钮、输入、标签、分段切换、卡片、表格、空状态、表单行只有一套，都在 `apps/web/src/styles.css` 的"the base components"一段；页面只负责摆放，除对话与应用框架外都在居中的一栏（`.page`，最宽 64rem）里。改样式时用 `node apps/web/scripts/shell-gallery.mjs <目录>` 把每一页拍成图片来看（明暗两套主题、1440 与 390 两种宽度，CI 不跑）。
- **收件箱的措辞、发起页的文件、应用的通知**（D68–D70）：智能体运行的事项在收件箱里用中文说明状态、交付的文件、等待确认的工具与失败原因；跟随器写的标题后缀与英文摘要是接口，样例在 `internal/runs/testdata/run_items.json`，Go 与前端的测试读同一份，改措辞时用 `UPDATE_RUN_ITEMS=1 go test ./internal/runs` 重写并同时改 `apps/web/src/runItem.ts`。发起页里 `format: idp-file` 的字段是选文件（整个表单最多 10 个）。嵌入的应用 10 秒最多 3 条通知，确认框同时只有一个，成员拒绝后 10 秒内不再问，超过的调用得到 `RATE_LIMITED`。
- **跟丢了的运行事项自己好**（D71–D75）：Workspace 重启或事件流断开后停在"运行中"、"等待确认"、"结果不可用"的事项，在成员打开收件箱或收件箱的事件流连着时，用他这次请求的凭据向 idp-host 对账：已结束的补上回答、来源与文件标记并作废票据，在等他的写成"等待确认"。只对他自己从这个工作空间发起的运行；事项的状态只往前走。收件箱的事件流在令牌过期时结束，客户端要会从上次的位置重连（页面自己会）。主体名 `idp-workspace` 不能作为生产者（403）。
- **网络出问题时页面仍然是对的**（D76–D79）：运行的事件流经 Workspace 转发时来多少刷出多少（以前攒够 4 KB 才到页面），在令牌过期时结束，慢得一次写超过 60 秒的客户端会被放弃。对话页断线后从最后一个读懂的事件接着读，不重复、不丢；连续 8 次连不上才说"和服务器的连接断了，运行可能还在继续。"，按"重新连接"接着读，不会把问题重发一遍。两条事件流 45 秒没有任何字节就重连（保活是 15 秒一次，前面的反向代理不能缓冲它们）。令牌刷新只在登录服务明确拒绝时才登出；收件箱的事件流重新连上后重读一次列表，最多每 30 秒一次。
- **错误信息里不带内部的东西**（D80–D83）：调用 idp-host、idp-cmi、idp-eer 失败时，成员、应用与调用记录里只有系统的名字、状态码与错误码；地址、凭据文件的路径在 Workspace 的日志里（`cause` 字段）。早先存下的记录在读出时洗掉地址；什么算地址，Go（`internal/workspace/address.go`）与前端（`apps/web/src/errors.ts`）各有一份，测试读同一份 `internal/workspace/testdata/addresses.json`，改规则时三处一起改。并发或当日用量超限时页面说"请稍后再试"。文本长度按字符算，与契约一致。
- **创建运行等得够长，建成了就不会丢**（D87–D90）：创建运行的那一次请求单独用 `targets.host.createTimeout`（缺省 30 秒，最多 40 秒；只有 `targets.host` 认这个键），其余对 idp-host 的请求仍用 `timeout`（缺省 10 秒）；连接打不开 5 秒就放弃（所有下游都是）。三层要嵌着：idp-host 的 `IDP_HOST_CREATE_BUDGET`（20 秒，另加至多 5 秒的排队）＜ `createTimeout`（30 秒）＜ 本服务的写超时（60 秒）；前面的代理要让 `POST …/actions/invoke` 等到 60 秒。创建没有得到回答或得到 5xx 时，按运行号去问 idp-host 有没有建成，建成了就按成功处理（日志里一条 `idp-host made a run and did not say so`）。目标系统动作之后写条目、开始跟随、记调用，都不因浏览器离开而中断。对话里上一次运行还没有结束时，页面直接这样说
- **契约里的上限在写入时都执行，转述的拒绝不带地址与令牌**（D91–D95）：超过契约的清单、收件箱条目、关闭与工作上下文答 422，不再原样存下或答 500；文字里有 NUL 也是 422。`tests/integration/contract_limits_test.go` 的用例由 `api/contracts/schema.json` 生成：给契约加上限、字段或 `pattern` 时它会红，直到服务端跟上、表里写明。idp-host、idp-cmi 的 4xx 信息转给调用方之前去掉地址与令牌（`internal/workspace/relayed.go`，用例在 `addresses.json` 的 `strict` 下），`kb://…` 与 `office-assistant:10` 这样的标识符留着；下游的错误代码不像代码时换成 `HTTP_<状态码>`。
- **请求指标与告警**（D97–D100、D103、D104）：设了 `IDP_METRICS_LISTEN` 时，`/metrics` 里有每个路由的请求数与时长（`route` 是路由的模板，从不是路径；被令牌拒绝的请求记在它要的那条路由上）、正在处理的请求与开着的事件流、动作调用的结局（`outcome`：`succeeded`、`refused`、`unavailable`，以及目标没有被调到的两种：`internal` 是本服务自己失败了，签名密钥坏了；`credential` 是没有凭据去调，多半是身份提供方，D103）、数据库是否连得上、版本。500 是本服务自己的毛病，502 是后面的系统（或者没有凭据去调它），499 是调用方先走了；事件流与 401 只计数不计时。内部的文件端点是另一个 mux，不在这些指标里。失败日志里也只有路由的模板与下游的协议、主机名，没有路径与查询串（D104）。八条告警、每条的测试与说明在 [`deploy/observability/`](deploy/observability)；**规则要在新版本上线之后再装**，否则"指标没了"那条会先响。
- **与 agent 对话**（D22）：壳的"对话"页——选一个已安装应用提供的 agent，消息的回答逐字流出，每个工具调用的参数与结果、等待确认的工具调用（成员在页面上确认或拒绝）、取消、运行中插话（D120–D122：说给正在进行的运行，下一步开始时送达；没赶上的由成员决定要不要作为新消息发）、回到旧对话；智能体要用浏览器打开一个地址时（D105–D109），确认卡片显示将要打开的那个地址的主机名与全文，运行读过内部数据而地址是智能体写的时逐项列出它带了什么，看不出地址时只能拒绝；智能体向成员提问时（D125–D128，要 idp.telos.host 1.27.0 与允许 `askMember` 的发布）显示一张可以选、可以写、也可以不答的卡片，直接打字也算回答，收件箱写"等你回答"（**先升本服务，再升 idp-host**）；Workspace 用成员自己的令牌中继 idp-host 的运行事件、线程、决定与回答（只触达成员从这个工作空间发起的运行与线程），idp-host 仍是它们的所有者。
- **已连接的服务**（D30）：配置 `targets.connections`（idp-mcp-bridge 的内部 API、令牌交换的受众、Workspace 的公网地址）后，成员在壳的"已连接的服务"页给自己连接第三方服务（GitHub、Notion 等）：每个服务一次，在对方的页面上用 OAuth 授权，令牌由连接桥保管，Workspace 与智能体都看不到。页面列出每个连接的状态（未连接、已连接、需要重新授权与原因），连接、重新授权、断开（先确认）；有桥的评审角色的运维另看到评审账号的状态与连接 / 断开。回调落在 Workspace 自己的 `/oauth/callback`：只有这位成员自己发起的、没用过、10 分钟内的授权才会交给桥，其余一律不调用桥。`/oauth/client/<id>.json` 公开托管连接的客户端元数据文档，且只有文档的 `client_id` 正是这个地址时才发。对话里工具调用因没授权失败时，显示"需要先连接 <服务>"和去自己的页面的按钮；成员授权后再问一次。没配置时没有页面、没有路由。设置、回调路径与桥那一侧要对应的配置见 [`deploy/kubernetes/README.md`](deploy/kubernetes/README.md)。
- **成员的文件**（D23）：成员上传文件（只有所有者能看、下载、删除；类型白名单、拒绝宏、校验内容），动作用 `format: idp-file` 收文件；`host.run` 为每个附件签读票据、再签一张交付用的写票据（idp-host 契约 1.8.0），idp-sandbox 在内部监听（`IDP_WORKSPACE_INTERNAL_LISTEN`）上凭票据取文件、交付做好的文件；对话页可附文件、下载交付物。文件内容缺省在 PostgreSQL，`IDP_WORKSPACE_FILE_STORE=s3` 时放进 S3 兼容的对象存储（RustFS 等；按 SHA-256 核对，D24）。
- **我的记忆**（D21）：配置 `targets.cmi` 后，成员在壳的"记忆"页查看并删除助手存进 idp-cmi 的对话记忆（`GET /v1/me/memory`、`DELETE /v1/me/memory/{id}`、`DELETE /v1/me/memory`），始终用成员本人的令牌（可令牌交换）调用 CMI；删除写审计，不含内容；未配置时 404 `NOT_CONFIGURED`，壳隐藏该页。
- **知识库页面**（D35，KB5；约定在平台仓库的 `docs/adr/kb5-api.md`）：同一个 `targets.cmi`，不另配置。壳多三个页面：**我的知识库**（成员的个人库：文档列表带状态与转换进度、撤回、对 `failed`/`no_text` 的"重新处理"；上传单个文件、整个文件夹——`<input webkitdirectory>` 取相对路径，逐个上传、同时最多 2 个（CMI 对一个调用者的限额，遇 429 退避重试，失败的文件撤回它写下的版本）、每个文件一条结果；同一个文件走文件夹或 zip 得到同一个 uri（NFC、Go 的 `url.PathEscape`，名字含控制或双向字符的拒绝；共用向量在 `tests/vectors/`）——或 zip，zip 交给 CMI 的导入任务并轮询每个条目的结果；内容完全相同的显示"与 … 相同，只入一份"）、**知识库管理**（只有 CMI 说他能管理某个库——`canManage`，来自 CMI 成员路由 `GET /v1/knowledge/bases`，Workspace 不自己判断——的成员看得到，且只在 `canWrite` 的库里提供上传：按类别、状态、负责人、复核到期筛选，上传时填业务对象、类别、生效日期、负责人、复核日期，待处理的报错可标为已处理）、**文档页**（大纲、读出某一处的文字、原件下载、别名、"报错"）。引用列表里的知识来源有"打开"（到文档页的那一处：来源带结构化位置 `locator` 时——idp-host 契约 1.14.0 起——打开到大纲里 `locator` 相同的那一项，大纲里没有就按这个 `locator` 直接读；老的运行没有 `locator`，退回按 `where` 的标签找）与"报错"（带上位置）；收件箱有"知识库报错"一栏，每次显示时向 CMI 查 `assignedToMe=true`，Workspace 不存报错。路由在 `/v1/knowledge/…`（不挂在工作区下），**始终用成员本人的令牌**（可令牌交换），从不用服务凭证；上传与下载都是流式（不进内存），原件上限 50 MiB（10 分钟）、zip 上限 128 MiB（5 分钟；更大的拆成几个 zip，或直接上传文件夹），超限在问 CMI 之前就拒；下载一律是不渲染的附件（`Content-Disposition: attachment`、`nosniff`、`Content-Security-Policy: default-src 'none'; sandbox`）；所有文字按纯文本渲染，原件从不在页面里打开；CMI 的错误只转述状态、代码与（去掉地址的）说明，404 仍是 404。
- **登录与令牌**（M3）：壳以 OIDC 授权码 + PKCE 登录；应用可申请 `identity.token`，由 Workspace 签发给应用后端的短期 ES256 令牌（`/.well-known/jwks.json`，`packages/bridge` 的 `verifyAppToken` 校验）；下游凭据可用 RFC 8693 令牌交换。真实 Keycloak 的端到端：`OIDC=1 BROWSER=1 bash deploy/e2e.sh`。
- **删除会话与主体擦除**（H6，ADR D37，契约 1.7.0；设计在平台仓库 `docs/adr/h6-erasure-design.md`）：成员在对话页点"删除会话"（有确认），`DELETE /v1/workspaces/{ws}/conversations/{thread}` 回 202，会话立刻不再出现在列表里，一个**持久的删除任务**（表 `thread_deletions`，后台重试，重启不丢）依次做：Workspace 一侧给这个会话的每个运行写墓碑（跟随进程之后写不回收件箱事项）→ 用**成员自己的令牌**调 idp-host `DELETE /v1/threads/{id}`（idp-host 自己通知 CMI）→ 清理本地（调用记录的结果换成墓碑并保留行、收件箱事项与标记、工作上下文、交付给成员的文件与对象、票据使用记录）。成员的会话已结束时任务停在 `awaiting_session`，成员下一次带令牌的请求（列表、进度）把新令牌交给它继续。删掉的会话与运行对成员本人回 410 `GONE`（别人仍是 404）；页面显示"这个会话已删除"并转到新对话，浏览器不再把提问写进 `localStorage`（标题从 idp-host 读，只在内存），也清掉 `sessionStorage` 里的会话 id。**主体擦除**：`POST /api/v1/erasures`、`POST …/{id}/approve`、`GET …/{id}`（角色 `ws-eraser`，管理员不算；`Idempotency-Key`；四眼；自擦除 409；主体只存租户密钥下的 HMAC；记录保留），净化调用记录的结果与错误信息、工作上下文、收件箱事项的文字与指派、标记、文件与对象、审计里的成员名；成员资格不动（那是停用账号）。删除与擦除用**专门的数据库角色** `idp_ws_eraser`（`idp-workspace ensure-eraser-login`，`IDP_ERASER_DATABASE_URL`；没配则这些路由 503），`idp_ws_app` 没有加任何删除权限。`IDP_WORKSPACE_ERASURE_KEY[_FILE]`（至少 32 字节）是 HMAC 与封存成员令牌的主密钥；没配则不能擦除主体，删除任务只在内存里持有令牌（重启后等成员下一次请求）。RUNBOOK 要写明：备份与 WAL、日志与追踪的保留期、模型提供方缓存、A2A 对端不在承诺范围；擦除前先停用账号（第 0 步）。
- **图片给能看图的模型：查看票据**（D40，契约 idp.telos.host 1.17.0）：`IDP_WORKSPACE_FILE_VIEW=on`（缺省关）时，PNG、JPEG 附件在条目里多带一张 `viewTicket`（`kind: view`），idp-host 凭它向内部端点 `GET /internal/v1/files/view` 取回图片；只交 png、jpeg，不超过 `IDP_WORKSPACE_FILE_VIEW_MB`（缺省 5，**必须与 idp-host 的 `images.maxBytes` 相同**），存储的敏感级别不得高于票据里签的级别，运行结束即作废，使用次数上限 `IDP_WORKSPACE_FILE_VIEW_READS`（缺省 64，不是安全控制）。**部署顺序：先升 idp-host（1.17.0），再打开开关；回滚 idp-host 之前先关掉开关**（只认 1.16.0 的 HOST 对 `viewTicket` 回 422）。有效期 `IDP_WORKSPACE_FILE_VIEW_TTL_MIN`（缺省 = `IDP_WORKSPACE_FILE_TICKET_MIN`）；运行结束的记录保留到最长的有效期之后；跟随者是一个 goroutine，Workspace 重启之后运行可能永远不会被标记结束，这时只靠有效期，所以要让长运行能续跑看图，有效期不要短于 agent 的 `runTimeoutSeconds`。内部端点 8561 要让 host-worker 到得了（compose 里同在 `upstream` 网络；生产要加 NetworkPolicy）。
- **后续轮次再给模型看以前的图**（D101、D102，契约 idp.telos.host 1.23.0）：再打开 `IDP_WORKSPACE_FILE_VIEW_EARLIER=on`（缺省关，要先有 `IDP_WORKSPACE_FILE_VIEW=on`，否则启动失败）时，会话里的每次提问还带上这个会话以前的提问附过的图——成员自己的 PNG、JPEG，还在、没过期、没被 idp-host 扣下，最新的至多 4 张，每张一张绑着新运行的查看票据；idp-host 至多再显示 2 张。查不出来只记一条日志，提问照常。交付物的敏感级别把这些图也算进去。**部署顺序：先升 idp-host（1.23.0），再打开开关；回滚 idp-host 之前先关掉**（只认 1.22.0 的 HOST 对这个键回 422，带图会话里的每一次追问都会失败）。
- 契约 `idp.telos.workspace` 1.10.0（钉住的 idp.telos.host 是 1.25.0；idp-host 1.15.0 的 `DELETE /v1/threads/{id}` 是调用而非契约对象）在 [`api/contracts/`](api/contracts)（`go test ./internal/workspace -run TestContract`），接口见 [`api/openapi.yaml`](api/openapi.yaml)。
- 调 idp-eer 的审批接口（eer/v1，没有登记）由三个 schema 的逐字节拷贝钉住（D86）：[`internal/dispatch/testdata/eer-v1/`](internal/dispatch/testdata/eer-v1)，`go test ./internal/dispatch -run TestEERDecisionContract` 按它校验实际发出的请求；拷贝与 idp-eer 的原件是否相同由平台的 `tools/platform.py check` 比。

## 运行

```
make test               # gofmt、vet、单元与契约测试
make test-integration   # 真实 PostgreSQL（Docker）上的集成测试，假 idp-host / idp-eer / 应用后端
# 告警规则的测试（promtool，用镜像库里的 Prometheus 镜像）：命令在 deploy/observability/README.md，CI 里有同一步
make test-web           # 前端（npm workspaces）：bridge 与 web 壳的类型检查和测试
make test-web-build     # 构建 web 壳并检查：界面渲染器不在主包里，主包没有超过基线 3 kB（要先装过依赖）
make audit-web          # npm audit（只查会发布的依赖）：高危与严重拦下，带日期的放行清单见 apps/web/scripts/audit-allow.json
bash deploy/e2e.sh      # 镜像（含 web 壳）+ PostgreSQL 的 compose 端到端；HOST=1 加真实 idp-host，BROWSER=1 加 Chromium 冒烟
npm run dev -w apps/web # 壳的开发服务器，API 代理到 127.0.0.1:8560
```

CI 与 `deploy/e2e.sh`、`make test-integration` 里的第三方镜像（PostgreSQL、RustFS、Keycloak）先由 `deploy/pull-image.sh` 显式拉取并重试（最多 5 次，间隔 15、30、60、120 秒；本机已有则跳过），因为公共 registry 对匿名拉取按来源地址限流，而 CI 的 runner 与许多项目共用地址。

`idp-workspace migrate`（owner 连接）→ `idp-workspace ensure-login idp_ws_svc` → `idp-workspace seed-tenant acme` → `idp-workspace serve`（环境变量见 `cmd/idp-workspace/main.go`）。可选配置文件 `IDP_WORKSPACE_CONFIG`：

```yaml
targets:
  host:                                                              # 令牌交换：成员的令牌换成发给 idp-host 的令牌
    endpoint: https://host.example
    createTimeout: 30s                                               # 只管创建运行的那一次请求（D87）；大于 idp-host 的 IDP_HOST_CREATE_BUDGET 加 5 秒，至多 40s
    auth: exchange
    exchange: {tokenUrl: https://idp.example/realms/idp/protocol/openid-connect/token, clientId: idp-workspace, clientSecretFile: /run/secrets/exchange, audience: idp-host}
  cmi:  {endpoint: https://cmi.example, auth: exchange, exchange: {tokenUrl: https://idp.example/realms/idp/protocol/openid-connect/token, clientId: idp-workspace, clientSecretFile: /run/secrets/exchange, audience: idp-cmi}}  # 可选：我的记忆（D21）
  connections:                                                        # 可选：已连接的服务（D30）；auth 只能是 exchange
    endpoint: http://idp-mcp-bridge.idp-mcp-bridge.svc.cluster.local:8681
    auth: exchange
    exchange: {tokenUrl: https://idp.example/realms/idp/protocol/openid-connect/token, clientId: idp-workspace, clientSecretFile: /run/secrets/exchange, audience: idp-mcp-bridge}
    publicUrl: https://workspace.example                              # 只有协议与主机；桥的 IDP_BRIDGE_REDIRECT_URI = <publicUrl>/oauth/callback
  eer:  {endpoint: https://eer.example, auth: static, tokenFile: /run/secrets/eer, tenantId: eer-acme}
webhooks: {secretFile: /run/secrets/webhook}                         # 至少 32 字节
```

## 许可证

本仓库采用 [PolyForm Noncommercial License 1.0.0](LICENSE)：允许非商业用途，禁止任何商业使用。
