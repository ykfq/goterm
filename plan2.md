# GoTerm 2.0 —— mygo 原生 UI 迁移台账

> 本文是 `plan.md` 的迁移对照表：**旧功能 → mygo 实现 / 状态**。
> 迁移完成后，`plan.md` 只保留 1.x（Wails）历史，本文成为 2.x 的主台账。

## 0. 目标与非目标

**目标**

1. 窗口、控件、终端全部由 Go + `github.com/egoist/mygo` 原生绘制，运行时不启动 WebView2，不依赖 Node、npm、Vue、xterm。
2. 保持 GoTerm 1.4.0 的既有能力（连接、认证、标签、终端、SFTP、传输、主机资产、设置、日志）。
3. 三个明确指标：切标签后键盘直接在终端；大输出时内存有硬上限；会话输出可落盘。
4. 产物仍是单个 `goterm.exe`，由 `mygo build` 打包（自带 libghostty-vt）。

**非目标**

- 不保留 Web 前端、Wails 绑定、xterm 插件生态。
- 不为兼容而保留旧的 localStorage 设置（见 §4.9）。
- 不改 SSH 协议栈的行为与红线（`plan.md` 红线 1–8 全部继续生效）。

## 0.1 实施进度（2026-11-10，`mygo-native` 分支）

**已落地（有代码 + 测试）**

- 模块与依赖：Wails/Node/前端目录已删除；`go.mod` 只留 mygo、x/crypto、x/text、sftp、wincred；
  `go tool mygo build` 可产出 `GoTerm.exe` + `ghostty-vt.dll`。
- 原生界面：侧栏（搜索/分组/双击连接/右键编辑删除）、标签栏（状态点/关闭/右键）、设置对话框
  （Appearance/Behaviour/Storage）、主机编辑、Known hosts、确认框、关于框。
- 连接：密码/私钥/agent、跳板机、2FA 提示、口令提示、密码错误重试（上限 3 次）、
  主机密钥 TOFU 与拒绝变更、闲置保活。
- 终端：`terminal.Conn` 直连 SSH 字节流（`internal/sshx/attach.go`），4 MB 有界队列背压。
- **需求 1**：`selectTab` 对每标签 `ui.Handle.Focus()`；`focus_test.go` 用真实 terminal 视图
  验证“点标签 → 键盘在终端”，并做了破坏性验证。
- **需求 2**：队列上限单测（写入阻塞、峰值不超过上限）、VT `Scrollback` 字节上限、无 WebView。
- **需求 3**：`AttachOutput` 与日志共存；`TestAttachedTerminalGetsTheBytesAndTheLogToo`
  用真实 SSH 服务器验证“终端收到的字节 = 日志内容”，且不再发 base64 事件。
- 转码：`internal/encode`（GB18030/Big5/Shift_JIS 流式解码，跨读边界安全）。
- 搜索：终端 `Search/SearchNext/SearchPrevious` + 原生查找条。
- **P1/P2**：主机导入导出（scrypt+AES-GCM，原生保存/打开对话框，往返测试含密码）；
  SFTP 面板（列出/上传/下载/新建/重命名/删除/刷新、路径栏、状态与进度）；
  拖文件到终端即上传；`Ctrl+Shift+E` / 标签右键 / View 菜单开关；`--files` 启动即开。
- **P3**：`transferConn` 把 `trzsz-go` 的 `TrzszFilter` 接在 SSH 字节流上，trzsz 与 ZMODEM 都已启用；
  下载默认落到 `%APPDATA%\goterm\downloads`，上传弹原生文件选择框；关掉了库的 Windows 控制台协议改写。
- **下载去向两个协议问同一句话**（2.2）：`tsz` 与 `sz` 都弹同一个原生目录选择框。
  `sz` 在 ZMODEM 握手前问；`tsz` 由 `transferConn.Write` 问——**按住那一下回车**，
  等答案出来再决定要不要把命令送出去。反过来在字节流里按住 `::TRZSZ:TRANSFER:` 试过，
  trzsz-go 的握手在部分时序下会崩（`zlib: invalid header`），所以一个字节的协议流都不碰。
  用户说"不"就只吞掉回车，命令还留在提示符上没执行。
  只认一行的第一个词：`cd /tmp && tsz x` 与 ↑ 调出的历史命令不弹框，落回默认目录。
- **取消 lrzsz 不再卡住会话**（2.2）：目录框被取消时，之前只是本地返回错误，
  远端 `sz` 还在等那个永远不来的 ZRINIT，它的 shell 排在后面，终端又是 raw 模式，
  于是 Ctrl+C 与回车都进了协议读——只能关标签。现在取消即发 `zmodem.Cancel()`
  （ZABORT + ZFIN），并有 2 秒静默窗口，不把对端的收尾帧当成新一次传输。
  `TestLrzszCancelReleasesTheRemote` 用真 SSH 验证：屏幕出现 `canceled`，再敲一行能得到提示符响应。
- **rz 上传此前根本发不出去**（2.2）：对着真 lrzsz 的语义逐条纠正——
  binary 帧少了每帧都有的 4 字节 offset（对端会把文件头 4 个字节当成偏移），
  二进制头也没有自己那枚校验和（对端会把数据头两字节当成校验和，判为坏帧）；
  ZFILE 描述符写死 `0 0`（等于告诉 `rz` 这是空文件）、ZEOF 偏移写 0；
  窗口用 ZCRCG 结尾却等一个真 `rz` 永远不会发的 ZACK——选完文件就此不动，
  正是用户看到的"没反应"。现在 offset、header 校验和、真实大小、ZCRCE→ZEOF→ZRINIT
  的顺序、ZCRCQ 窗口回 ZCRCR、ZRPOS 重传都对齐 lrzsz；CRC 覆盖的是**转义前**的字节
  （lrzsz 在决定转义之前就把字节喂进校验和）。
- **镜像测试证明不了互操作**（2.2）：`internal/sshtest/lrzsz` 原来的 `rz` 用的就是我们自己的
  `zmodem.Receiver`，两边自说自话。新增 `rzstrict`：按真 `rz` 的脾气来的接收端——核对描述符里的
  大小、核对每帧 offset、每个 ZCRCQ 必须等到 ZCRCR 才继续、ZEOF 的数量必须与描述符一致。
  `TestLrzszUploadSurvivesARigidPeer` 用 114688 字节（四个窗口）打过去；改之前它连一字节都收不到。
- **sz 下载侧同步补上**：接收端回 ZCRCR（不然对端发完一个窗口就停住）、按帧里的 offset 落位、
  ZEOF 数量与收到的字节不符直接报错，不再悄悄存下一个短文件。
- **目录框的按钮**：Windows 的目录选择框写着"打开"，用户会以为不能选。现在显式给
  `ButtonLabel`（"Choose This Folder"）；空选择不再静默当作取消，状态栏会说 `no folder chosen`。
- **P4 部分**：标签拖拽换位（带活动标签跟随测试）；远端编码切换对已开会话即时生效
  （`decodingReader`，不重建终端）。
- **关键字高亮**：`internal/highlight` 在解码后的字节流上注入 SGR。只处理不含 ESC 的纯文本行；
  让位规则看**程序有没有自己上色**（`colourSeen`）：`vim`/`top`/`htop`/跳板机菜单这类自己画色的
  屏幕，以及 `grep --color`、编译器彩色诊断这类已着色的行，一律不接管；`less` 看纯文本时没有
  自己的颜色，因此和 `cat` 一样上色（2026-11-20）。覆盖 `cat`/`tail`/`head`/`ps`/`tee`/`less`
  与普通日志的关键字、级别、IP/URL/时间、shell/bash 命令、syslog 与 nginx 日志/配置；设置里可即时开关。
- **自定义高亮关键字按行上色**：格式 `颜色: 词1|词2`，颜色可写 `RED`/`GREEN`/`YELLOW`/`BLUE`/
  `MAGENTA`/`CYAN`/`WHITE`/`GREY`/`BLACK` 或 `#RRGGBB`，不写颜色则用默认色（亮品红），旧的无颜色
  单词表照旧可用；回车可续行（文本框内容不再每帧重建），颜色名写错会在对话框里点名提示。
- **设置对话框可拖拽调整大小**：尺寸存 `settingsWidth`/`settingsHeight`（440–1200 × 340–960），
  右下角把手用 `Dragged()` 逐帧增量，拖动中即夹紧，`DragEnded()` 时落盘一次。
- **侧栏 SFTP 会话列表**：侧栏左下角按会话列出可浏览的连接（有活会话，或面板仍开着的断开会话），
  双击在其终端右侧打开面板；行上带状态点、当前远端路径与 `user@host`，右键可开/关文件面板、
  跳到该标签、重连。断开的会话只显示「Closed — reconnect to browse」，不会开一个只会报错的面板。
- **SFTP 面板接拖放**：本地文件拖到面板上，就传到它当前显示的目录；拖动经过时描边高亮。
- **设置页的滚动条不再压住控件**：mygo 的滚动条画在内容之上，所以设置页在右侧留出
  `Theme.ScrollbarWidth + 2` 的空白（默认 8 DIP）；关键词输入框用 `KeepScrollbars(true)` 常显
  自己的滚动条。Storage 页也套上同一个滚动容器，弹窗拖到最矮时内容不再溢出面板画到遮罩上。

**新增（2026-11-12，开发环境迁到 Linux）**

- **保活制度修正**（JumpServer 60 分钟断线）：连接级探针默认间隔 45s→**15s**，探测超时独立成 5s；
- **按键保活默认开启 + 时序修正**（2.2.0 真机仍被踢）：旧文件缺 `version` 时迁移成开并重写；预约时间改为
  **上次按键 + 窗口**（输出完全不参与，否则一直打印的程序会让键击饿死），抖动只提前不推后；`pause` 改成
  单个定时器而不是 100ms 轮询（轮询掩盖了"唤醒时按 now 重排、节奏翻倍"的 bug）。
  `TestNudgeNeverLandsLaterThanTheWindow`、`TestIdleKeystrokeDefeatsAUserActivityPolicy`、
  `TestAFreshStartArmsTheIdleKeystroke`、`TestContinuousOutputDoesNotPostponeTheKeystroke`、
  `TestNudgeSurvivesALoneEscape` 钉住；
  停发条件从「键盘闲置到窗口」改为「闲置到窗口 **且** 窗口不可见（`Manager.SetDetached`，
  由 `OnFocus/OnBlur/IsMinimized` 上报）」。可见即继续防御，离开才放弃租约（红线 8 仍然成立）。
  决策与证据见 `docs/DECISIONS.md`「Keepalives」一节。
- **应用图标**：`resources/icon.png`（1024²）由 `resources/goterm.icon.jpg` 紧贴墨水裁切
  （2% 安全边）生成，未重绘；mygo 把它打进 exe，`icon.go` 同步 embed、`Open()` 用它设窗口图标。
  新版构图就是 "G + 终端徽章"（1106×716），方形图标里 G 占比足够，所以之前为 GT 字标加的
  单字母小图（`icon-small.png`）已删除，一套图各尺寸通用。
  `resourcesExclude: ["*.jpg"]` 让设计稿只进二进制、不随 exe 发布。
- **自定义高亮关键字**：`settings.json` 的 `highlightWords`（≤64 条，单条 ≤64B，去重限幅），
  设置 → 行为 里逐行编辑，**即时作用到已开会话**（`SetWords` 走和 `SetHighlight` 同一条
  接口探测路径）。ASCII 词只整词匹配（ERR 不打错 error 的半个词），含非 ASCII（日文/中文等）
  按子串匹配；不覆盖内置规则与程序自己的颜色。
- **单行顶栏**：隐藏系统标题栏（`TitleBarHidden`）与菜单栏（`AutoHideMenuBar`，Alt/F10 唤出、
  快捷键照常），视图自绘 30px 一行：方形徽标（点开与 Alt/F10 相同的菜单）+ "GoTerm"（拖动窗口）
  + 标签 + 新建按钮，平台窗口按钮由 mygo 画在右侧。左侧留白与侧栏同宽，标签从侧栏右缘开始；
  折叠后对齐窄轨。菜单由 `menu.go` 的一张表同时生成原生菜单栏与徽标菜单。
  徽标 22px（原先 16px 在 30px 行里几乎看不清，16px 标题栏是真痛点）。
- **侧栏折叠修复**：折叠后 `main` 列缺 `FillHeight`，列按内容收缩，标签栏与状态栏被拉进
  窗芯；现在外层 Row `Grow+Fill+Stretch`、内层 Column `Grow+FillHeight`。
  `TestCollapsedSidebarKeepsChromeAtTheEdges` 钉住（回退到旧布局时状态栏实测落在 y=462/800）。
- **Linux 开发环境**：`build/test.sh`（vet + 全测试）；Go 1.27 工具链 +
  `https://mirrors.tencent.com/go` 写在用户级 `go env`，不入库。
  **Linux 已知问题（非本项目）**：mygo 的 libghostty-vt 与 pango 在同一进程里会段错误
  （Ghostty 静态链了自己的排版库）。`test.sh` 用 `MYGO_GHOSTTY_VT=/nonexistent`
  让终端引擎类测试在 Linux 上确定性 SKIP（与库缺失时同一出口）；Windows/macOS 不受影响，
  终端插件由 CI 在 Windows 上验证。

**新增（2026-12-01，粘贴键让位给 vim）**

- **Ctrl+V 不再粘贴，改走 Ctrl+Shift+V**：mygo 在 Windows 上的默认键位（沿用 Windows Terminal）
  把 Ctrl+V 绑成"剪贴板非空即粘贴"，于是 vim 的块选择（Ctrl+V）在剪贴板有内容时——也就是复制了要改
  的代码之后——永远进不去。现在用 `Options.Keybinds`（`paste_keys.go`）覆盖：`Ctrl+V → ActionNone`
  （原样把 0x16 交给程序，和 Linux 上默认、以及所有不做剪贴板绑定的终端一致），
  `Ctrl+Shift+V → ActionPaste`（与默认的 Control+Shift+V 一致，另保留 Shift+Insert）；
  macOS 的 Command+V 不动。行内粘贴仍走 `OnPaste`（多行先问，见 §2.3）。
  `TestPasteKeyWinsOverTheDefaults` 以 Windows 形状的默认表验证覆盖后 Ctrl+V 无绑定、Ctrl+Shift+V 粘贴
  （去掉覆盖即红）；`TestControlVPastesNothingAndReachesTheProgram` 在能加载终端引擎的平台上逐字节钉住
  （本机 glibc 2.17 载不动 native 库，此处 SKIP，Windows CI 会跑）。

**新增（2026-12-02，单词分隔符）**

- **双击选词的分隔符可配**：mygo 终端把双击选词整段交给 libghostty-vt，它的分隔符是写死的
  （空格、制表符、引号、括号和 `|:;,<>$` 等），路径、选项、URL 里的 `/ = ? & @` 一律留在词内。
  在 mygo fork（`feat/terminal-word-separators`）加 `Options.WordSeparators` 与
  `Terminal.SetWordSeparators`，经 `GHOSTTY_SELECTION_GESTURE_EVENT_OPT_WORD_BOUNDARY_CODEPOINTS`
  传给选择手势——这个选项在 mygo 现有的 pinned 库里就有，因此不必重建 native 库，也不碰其余语义：
  分隔符上双击选中该段分隔符、双击后拖动按整词、三击选行、Alt 矩形拖选都仍是 Ghostty 的行为。
  空值保持 Ghostty 默认，不设的应用行为完全不变。
  GoTerm 侧：设置 → 行为 →「Double-click word separators」，默认填入 Ghostty 的列表，
  改完即时作用到已开会话（终端没这方法时按接口探测跳过，旧 mygo 仍可编译）。
  测试：`word_test.go` 用真实终端逐词验证（默认 `foo=bar`、`=` 为分隔符时 `foo`、分隔符上选中 `=`、
  整词拖动 `foo=bar baz`、清空后恢复默认）；本机 glibc 2.17 载不动 native 库，这些用例在此 SKIP，
  与 Windows 验证相互独立的部分（设置默认值/限幅/落盘）在 `internal/settings` 有本地测试。

**尚未落地**

- P4：回看大小对已开终端需重连（终端库没有运行时 setter）。
- 高亮 `.msyn` 导入已落地（见下方台账）；自定义关键字与导入的规则都会让位于程序自己画的颜色。
- P5：automation 端到端脚本、CI 首次全量验证。

**验证记录**

- `go build ./...`、`go vet ./...` 通过。
- `go test .`：焦点两项、SFTP 面板渲染/选中、尺寸与进度格式、导出→删除→导入（含密码）、
  标签换位、trzsz 真实下载（sshtest 的 TrzszShell，57 KB 字节目录一致）均通过。
- `go test ./internal/sshx`（输出队列/背压/日志共存）通过。
- `go test ./internal/highlight`：纯文本着色且字节不变、程序颜色优先、备用屏幕/绝对光标不接管、
  跨块 ESC、二进制与超长行直通、关闭后完全透传、Reader 小缓冲不丢字节。
- ZMODEM 两个方向都已自动化：`internal/sshtest/lrzsz` 提供远端 `rz`/`sz`，`TestLrzszUpload` 与 `TestLrzszDownload` 都在真实 SSH 上通过。
- 真机：`--connect --files` 连本地 sshtest（SFTP 根目录预置 `logs/`、`readme.txt`），
  面板正确列出条目，终端与面板并排 68 列；截图只留在本地。
- 真机：`--connect` 连本地 sshtest，窗口显示终端、直接发送按键即到达会话；截图只留在本地。
- 打包：`go tool mygo build -platform windows/amd64` 产出 `GoTerm.exe` + `ghostty-vt.dll`；
  用该产物连 sshtest，日志文件 `logs/goterm-<时间>-tester_127.0.0.1_2222.log` 正常写入。
- （2026-11-12）bastion 制度：`sshtest` 新增 `HangUpAfterSilence` 模拟堡垒机静默断连，
  `TestJumpHostKeepsAQuietSessionAlive` / `TestQuietTargetKeepsItsSession` 在无一次按键的
  三个窗口后仍 connected 且 PTY 零增量；对照面 `watch()` 证明策略确实会杀（关保活必死），
  `TestAKeepaliveSlowerThanTheBastionLosesTheSession` 证明慢于窗口的间隔救不回来。
  idle 全套改写为双条件（可见不停、离开才停），`go test ./internal/sshx` 全绿。
- （2026-11-12）Linux：`./build/test.sh` 全绿（Go 1.27.4 + 腾讯镜像）；
  交叉编译产出可跑的 `GoTerm.exe` 已验证。
- （2026-11-12）自定义关键字：`internal/highlight/words_test.go`（大小写、整词、CJK 子串、
  不压内置、长词优先、中途换表即生效）+ settings 解析/限幅/落盘往返测试。
- （2026-11-20）`less` 高亮：`internal/highlight` 的 `colourSeen`；真实 `less -R` 抓包形状的
  测试、搜索反显只挡一行、vim 屏幕逐字节不变；破坏性验证去掉 `colourSeen` 即变红。
- （2026-12-07）lrzsz 传输能真正跑起来了。之前"选完目录/文件没反应"，不是对话框的问题，是**我们的 ZMODEM 与真 lrzsz 根本不是同一种语言**——
  所有测试都用我们自己的收发对打，两边错得一致，所以一直绿。用 pty（`script`）把真 lrzsz 0.12.20 拉到对面后，逐个对出来：
  ① 帧类型编号整套错：`ZFILE=2`（应 4）、`ZDATA=3`（应 10）、`ZEOF=4`（应 11）、`ZSKIP=10`（应 5）、`ZABORT=13`（应 7）、`ZCRC=22`（应 13），
  真 `sz` 的 ZFILE 因此被我们当成 ZEOF。② `ZRINIT` 参数写了 6 字节，ZMODEM 头部固定 4。③ 头部字（偏移/ZEOF 计数）写成大端，真 lrzsz 用小端。
  ④ 头部 CRC 漏了 type 字节。⑤ 子包 CRC 漏了结束符（`CRC16(data+"k")`）。⑥ ZFILE 的名字塞进 hex header（只能放 4 字节），真 lrzsz 读不懂。
  ⑦ `hexHeader` 无参数时只写 type+CRC（6 位数字），ZFIN 被对面当坏帧丢掉。⑧ ZCRCW 窗口不收尾、也不回 ZACK。
  ⑨ ZFIN/ZEOF/ZACK 这类无载荷帧后面还去读子包，读不到就永久等。
  全部修完后 `TestRealSZDownloadsToTheChosenFolder` / `TestRealRZTakesAnUpload` 用真 lrzsz 双向跑通（没装 lrzsz/script 的机器自动 skip）。
- （2026-12-07）lrzsz 进度条按 trzsz 的样式画：`(1/2) <- file [██████░░░░] 45% | 1.2 MB/2.7 MB | 1.1 MB/s | 00:07 ETA`，
  传输中终端**不再停读**（协议字节仍旧不进屏幕，只放行进度），画之前隐光标、收尾恢复。
- （2026-12-07）lrzsz 的 `sz` 不再是"打开"对话框、取消也不再卡死。两处都是对着**真 lrzsz 0.12.20** 查出来的：
  ① 方向判断用 `len(Args) > 0` 认 `rz`，但真 `sz` 的开场 ZRQINIT **带 4 个 0 参数**（`**\x18B00000000000000`，pty 抓包），
  于是 `sz` 被当成上传，弹的是"打开文件"的那个框。现在按"有没有非零参数"判断（`Frame.Bare()`），
  `TestARealSZAnnouncesADownload` 用抓到的两个真帧钉住（sz 的 ZRQINIT → 下载；rz 的 ZRINIT → 上传）。
  ② 取消发的是 ZABORT+ZFIN，真 `sz` 根本不认，continue 每秒重发 ZRQINIT（屏幕上那串 `**B00000000000000`），
  只有关标签能出来。改成 **10 个 CAN + 10 个退格**（lrzsz 自己放弃时的写法），pty 实测立刻退出；
  解析器也把连续 CAN 认成取消（`TestZmodemCancelIsTheCharactersLRZSZHears`），取消后的 2 秒静默窗口**只丢协议帧**、
  不再把帧当文本打到屏幕（且不会像先前那样用阻塞读去数退格，把整个取消卡住）。
- （2026-12-07）翻页键：`PageUp` / `PageDown` 现在**滚动历史**（无修饰键），历史滚到头或遇到全屏程序（alt screen，没有历史可滚）
  时按键照旧交给程序——`Performable` 绑定，`TestPageUpScrollsTheHistory` / `TestPageUpReachesAFullScreenProgram` 钉住。
  之前它们根本没绑到滚动：按下只是把 `\x1b[5~` 打进 shell，"看不见历史"里有一半是这个。11-24 那批"把滚轮做成 PageUp/PageDown 菜单项"
  的过渡实现（`wheel.go` / `wheel_ui.go` / 菜单项 / app 级快捷键）随之删除：它只是把同样的按键再发一遍。
- （2026-12-07）重连不再多出一个终端：`startTerminal` 原先**每次连接**都 `terminal.New`，重连时新建的那个被丢掉——
  但 `terminal.New` 一旦拿到 Conn 就立刻 `go t.read()`，而 Conn 就是那个 tab 的 screen。于是每重连一次，
  同一个会话上就多一个读者；两个读者轮流吞字节。实测（容器里加载真 libghostty-vt，旧代码）：首连 1 个读者，
  重连一次 2 个、两次 3 个；`spam 3000` 只有 **1469/3000** 行到达屏幕（另一半被丢弃的终端吃掉），25 秒还没跑完；
  修复后 1 个读者、3000/3000、0.8 秒。现在终端只在**首次连接**构建（`needsTerminal` + `buildTerminal`），
  并且 `tabScreen.readers` 把"一个 tab 一个读者"变成可断言的量：`TestAReconnectLeavesOneReaderOnTheSession`
  在旧代码上报 `2 readers on the tab's screen after the reconnect`，修复后绿。
  `TestAReconnectKeepsTheScrollback`（历史仍在）两边都绿——**历史并没有被清掉**，用户看到的"输出没了"是半数输出
  从未到达屏幕、以及被截断的转义序列把画面打乱。
- （2026-11-26）键击窗口改成**每个会话自己算**：窗口从「该会话最后一次用户输入 / 自己最后一次键击 / 会话建立」三者最晚者起算，
  用户在某个标签敲键会重启**那个会话**的窗口（`Write` 里记 `lastInputAt` 并 `revive`），不再出现"刚用过的标签也被发回车、而且所有标签同时被发"。
  根因是窗口只从**连接建立时间**起算：开着超过一个窗口就永远处于"已到期"，于是任何一次重新装填（改设置、传输结束）都会让**每个**会话立刻各发一次回车。
  另修 `!opts.On` 分支只听 `stop` 不听 `wake`，导致开关从关到开最多要等 5 秒才生效（与 `setNudge` 注释承诺相反）。
  `TestAFreshlyUsedSessionIsNotTypedInto`、`TestEachSessionKeepsItsOwnWindow` 钉住（两条在修复前都红）。
- （2026-12-09）`.msyn` 导入做完了，并且是照 1.x 的设计（`docs/DECISIONS.md` 里那条）来的：
  新包 `internal/msyn` —— INI 读取（`Red=`/`Green=`…，`CaseSensitive=1` 时不加 `(?i)`）；编码 **UTF-8 优先、否则 Windows-1252**，
  保证正则里的 ASCII 逐字节不变；`Split` 只在**顶层** `|` 切分支（括号、字符类、转义里的 `|` 留在分支内）；每条分支单独编译，
  能编译的成为规则，编译不过的按"颜色: 原因"报出来，一条坏分支不影响整份文件。
  设置里新增 `msyn`（`[]PatternRule{colour, pattern}`）与 `msynName` 持久化；`highlight.SetPatterns` 把规则编译进高亮器，
  **有捕获组就只染第 1 组**（.msyn 习惯把词包在一组里、把边界放在组外），没有组就染整个匹配；顺序在自定义关键字之后，
  因此和关键字一样让位于程序自己画的颜色与内置规则；`Underline` 映射成下划线（我们的 `urlSGR`）。
  界面：设置 → 行为 → **Import .msyn…**，导入后显示"已导入 N 条规则（来自 <名字>）"，以及逐条未能编译的分支；另有 **Remove**。
  用你给的样本实测：**22 条规则通过、5 条被拒**（Go 的引擎不支持 `(?=…)`/`(?[` 这类 .NET 写法，另有两处括号不配对）。
  测试：`internal/msyn`（顶层切分、损坏分支、大小写、1252 回退、样本文件 22/5）、高亮（组着色、坏规则丢弃、让位给程序颜色）、
  设置往返、应用层导入（落盘 + 提示 + 跳过清单）、以及**真终端**集成测试（容器里跑，含样本文件）。
- （2026-12-08）让测试跑"真正的 UI 循环"：没有窗口时 `post` 不再**内联执行**，而是排队，由下一次 `view()`（也就是测试里的
  `tt.Frame()`）在这个协程上一次性排空——这正是窗口循环在生产里的语义。于是"后台协程写、窗口读"在测试里也不再是竞态，
  `-race` 才第一次有意义：根包从 **10 处 data race、2 个用例失败** 变成**连跑三轮 0 race 0 失败**。
  只改了一个用例（重连取验证码那条要在轮询里 `runQueue()`）；其余测试本来就走帧，语义不变。
  同时修掉 `-race` 背后最后一处真问题：`transferConn.Close` 关会话时，trzsz 的过滤协程可能正在写同一个 SSH channel
  （`x/crypto/ssh` 的 `CloseWrite` 与 `WriteExtended` 不同步，报在第三方代码里）。给 `sessionIn` 加一把与关闭共用的写锁，
  关闭前先等在手的那次写完成。原来那个偶发的 `TestDroppingFilesOnThePanelUploadsThem` 连跑 10 次全过。
- （2026-12-08）全项目审计（对照 AGENTS.md 的"最小完整改动"要求）：没有 TODO/FIXME/空实现，`gofmt`/`go vet`/全量测试干净。
  修掉两处，都是"缺一块"而不是"重构"：
  ① **一次性口令/密码提示的生产期数据竞争**：`askSecret`/`askOTP` 由**拨号协程**直接写 `a.prompt`，而窗口在 UI 线程读它。
  现在按项目既有的 `a.post(...)` 把提示的发布放到 UI 线程（`submitPrompt`/`cancelPrompt` 本来就在 UI 线程），
  `promptMu` 只保护"拨号协程 → 窗口"这一次交接，测试也从这条路读（`promptNow`）。
  `go test -race -run TestReconnectOnATwoFactor…` 因此从红变绿。
  ② 已知主机对话框只列了地址/类型/指纹，而记录里本来就有 `AddedAt`/`SeenAt`；补一行"trusted 日期 · last seen 时间"，
  一条不认识的密钥在一列熟的里面就能看出来（README 里"beyond listing/forgetting"那半句）。滚动条内存的"改设置即时生效"
  仍然做不到——终端插件只有读取/搜索，**没有** resize 接口，重建终端会丢历史，所以保持"对新标签/重连生效"并已在设置页写明。
- （2026-12-08）传输完成后**没有文件清单**，只打印一句 `saved 1 file(s)`，传完还得自己去目录里找。按 trzsz 的输出补上：
  下载 `Saved 1 file/directory to <目录>` + 每个文件一行 `- 文件名`；上传 `Sent 1 file/directory to the remote's working directory`
  + 每个文件一行 `- 文件名`（`rz` 写在它的当前目录，而这个是**远端**的目录，本地拿不到，只能这样如实说）。
  文件多于一个时数字随之变化（`2 file/directory`）。`TestLrzszUpload` / `TestLrzszDownload` 与 GB18030 用例都断言了这两行。
- （2026-12-08）进度条**在传输过程中仍然看不到**——真正的原因既不是版式也不是编码，而是**没人把它送到屏幕**：
  `lrzszPeer.Read` 在传输进行中只等 `<-done`（传输结束），而进度行是写进 `relay` 的；`relayWriter` 虽然 `signal()` 过，
  但那个等待根本没监听 `ready`。于是整场传输的进度行都攒在队里，结束时一次性放出来——而结束行 `\r\x1b[K…` 正好把最后一条擦掉，
  屏幕上就是"完全没有进度条"。修：传输进行中的等待改成 `select { <-done; <-ready }`，进度一写完就能被读走。
  之前的测试之所以全绿，是因为它们只**在最后**看屏幕（攒下来的字节也在里面），所以新增
  `TestTheBarReachesTheTerminalWhileTheTransferRuns`（传输未结束时读取必须立刻拿到进度行）与
  `TestTheBarSurvivesAGB18030Remote` 里的"传完之前就出现过进度条"断言。
- （2026-12-08）进度条"看不见"、`sz 不存在的文件` 卡死且无提示、下载完屏幕上多出 `OO`。三条都在本机复现后定位：
  ① 进度条其实一直在画，但**画对了地方、走错了路**：进度行是本程序生成的文本，却和远端输出一起经过**远端字符集解码器**。
  用户那台主机是 GB18030，`█` 的 UTF-8 字节 `e2 96 88` 被按 GBK 解成 `鈻…`——看上去就是"没有进度条"。
  修：`internal/encode` 增加编码方向 `Writer`，进度行先转成远端字符集再进 relay，回来正好还原
  （`TestTheBarSurvivesAGB18030Remote`：GB18030 会话里屏幕必须出现 `█`、不得出现 `鈻`）。
  ② `sz 不存在的文件`：真 `sz` 先 announce，再打一行 `sz: cannot open ...`，然后发 **10 个 CAN**。我们的帧前搜索是"整块丢弃噪声"，
  把同一块里的 CAN 一起丢了，于是永远等 ZFILE（而且那行解释也被吞掉）。改成**逐字节**扫描、每个字节前先查取消
  （`TestAPeerThatGivesUpBeforeAFile`，用真机抓的字节），并把丢弃的文本通过新增的 `Reader.OnNoise` 交给界面显示
  （上限 4KB），对端取消且没拿到文件时补一行 `lrzsz canceled`。
  ③ 下载收尾时远端 `sz` 回的 `OO` 按普通文本回显，贴在提示符前面。传输结束后的静默窗口里丢掉开头的 `OO`
  （支持跨块，`TestAFarewellIsNotPrinted`）。
- （2026-12-08）lrzsz 的进度条：下载**完全没有**进度条，上传的版式与 trzsz 不一致。两处都对着 `trzsz-go@v1.2.0` 的
  `trzsz/progress.go` 改：
  ① 下载没有条，是因为接收端**每个帧**才报一次，而真 `sz` 把整个文件塞进**一帧**，于是只有一次 100%。
  给 `zmodem.Reader` 加 `OnBytes`：每读到一个子包就报一次字节数，`Receiver.acceptFile` 用它在帧内累计并上报
  （`TestDownloadReportsProgressAsBytesArrive`：一帧 4 个子包 → 至少 4 次递增上报，末次等于文件大小）。
  ② 版式照抄 trzsz：`name [██░] 45% | 1.20 MB | 1.10 MB/s | 00:07 ETA`——单文件不再写 `(1/1)`（多文件才 `(i/n)`）、
  去掉方向箭头、不再写 `done/size`（trzsz 只写已传字节）、单位规则同 `convertSizeToString`（<10 两位、<100 一位、其余取整）、
  ETA 超过一小时给 `hh:mm:ss`、还没有速度时写 `--- B/s` / `--- ETA`、进度条填充用青色块（`\x1b[36m█\x1b[0m` + `░`）、
  限宽为终端列数，太窄时按 trzsz 的顺序先截文件名（50/40/30/20 列、`...` 结尾、最后整个丢掉）再减右侧字段、
  每秒最多重绘 5 次（`barAt` 节流）、重绘时 `\x1b[?7l…\x1b[?7h` 禁自动换行。
- （2026-12-08）上传成功后**光标空转三十秒才回到 shell**，且**个别 zip 上传失败并刷出一屏乱码**。两条都在本机复现并定位：
  ① **CRC 字节没转义**：lrzsz 的 `zsendline()` 连子包/头部的**校验和字节**都过转义表，而我们把它们原样写出。校验和里只要出现
  `0x18/0x10/0x11/0x13/0x0d` 等被转义的值，对方就把它当转义前缀，整帧判坏 → 请求重传 → 我们整文件重发 → 最终 EOF，
  剩下没写完的 ZMODEM 字节被远端 shell 回显，就是用户看到的那屏乱码。**只有部分文件**的校验和长这样，所以是"个别文件"。
  造一个 1024 字节载荷使其 `CRC16(data+ZCRCE)=0x11b0`（高字节是 XON），真 `rz` 当场拒收（`the peer would not take the file`）；
  修好后逐字节一致（`TestRealRZTakesAFileWhoseChecksumNeedsEscaping`）。头部的 type 字节与 CRC 同样补上转义。
  ② **道别顺序反了**：`rz` 的 `ackbibi` 是"**先 purge 输入** → 发 ZFIN → 只等 100ms 读 `OO`"。我们抢在它 ZFIN 之前发 `OO`，
  正好被那次 purge 清掉，于是它按 10 秒一次重发 ZFIN，三次共 **30 秒**才放弃——实测发送端 0.6ms 返回、`rz` **30.002s** 才退出。
  改回 `sz` 的 `saybibi` 顺序（发 ZFIN → **收到它的 ZFIN** → 回 `OO`），实测 `rz` **2ms** 退出
  （`TestRealRZLeavesWhenTheUploadEnds` 用 5 秒上界钉住）。上一轮"不等对端 ZFIN"的判断因此推翻：真正的问题不是等，而是顺序。
- （2026-12-08）上传**成功后**仍不退出，十多秒后二次弹"Choose the folder to save into"，取消才结束（用户实录）。
  读到 `lrz.c` 的 `ackbibi()` 就清楚了：`rz` 收完文件回 **ZFIN + 两个字面字符 `OO`**，而且**听不到 `OO` 就每 100ms 重发一次 ZFIN**；
  `lsz.c` 的 `saybibi()` 正是"发 ZFIN → 收到对端 ZFIN → 回 `OO`"。我们从没回过 `OO`，于是 `rz` 一直活着、一直重发 ZFIN，
  而那些 ZFIN 帧被我们的过滤器当成"新传输的开头"，不是上传就默认下载 → 选目录框。
  ① 发送端收尾改为 `ZFIN` + `OO`（`TestUploadSaysGoodbyeSoThePeerCanLeave` 断言会话最后两字节是 `OO`）；
  `OO` 紧跟 `ZFIN` 发出、**不等对端 ZFIN**——对端在文件之后、道别之前死掉的话，那次阻塞读会把标签永远挂在"传输中"（保活也因此一直是关的）。
  ② `accept()` 现在区分"不是开场帧"和"下载"：只有 `ZRQINIT`/`ZRINIT` 能开启传输，落单的 `ZFIN`/ack 直接丢弃、也不回显
  （`TestAcceptPicksTheDirection` 增加 `ZFIN after a transfer` 用例）。这一条不依赖计时器，所以哪怕对方的实现再啰嗦也弹不出框。
- （2026-12-08）lrzsz 的**上传**在真机上仍失败（用户报：`the peer would not take the file`、卡住、约 30 秒后二次弹
  "Choose the folder to save into"、随后 `rz: xxx removed.`）。这次不再靠猜：把上游 lrzsz 源码拉下来读 `lsz.c` 的
  `zsendfdata` 与 `zm.c` 的 `zsda`，并逐帧对拍本地真 `sz` 的字节，把发送端改成 lrzsz 自己的帧法：
  ① **每个 ZCRCW 都要等 ack**，之后的帧要**重新发一个 ZDATA 头**（rz 收到 ZCRCW 会把状态切回 `ST_HDR`，
  所以窗口边界是"独立一帧"而不是同一帧里的子包）；② ZRPOS 之后**第一个数据子包必须是 ZCRCW**（源码里的
  `need_wait`，注释写明 "the first data subpacket after a ZRPOS must be ZCRCW"），我们原来一上来就 `ZCRCG`；
  ③ 窗口长度取对端 ZRINIT 里声明的缓冲（`ZP0/ZP1` 小端）——真 `rz` 声明 0，所以整文件一帧（与 `sz` 一致），
  声明了窗口的接收端则按窗口走；④ ZCRCW 帧尾补 **XON**（`zm.c` 的 `if (frameend == ZCRCW) xsendline(XON)`），
  **任何帧都不再补 CR LF**（真 `sz` 不补）；⑤ ZEOF 改用**二进制头**（真 `sz` 发 `*\x18A\x0b...`，我们原来发 hex 头）。
  这些都钉在 `TestUploadAsksForItsFirstWindow`（声明 8192 缓冲 → 每窗一帧、首窗 ZCRCW、末帧 ZCRCE、数据逐字节对得上）、
  `TestUploadWithoutAWindowTravelsInOneFrame`（声明 0 → 整文件一帧 ZCRCE）；真 lrzsz 0.12.20 双向测试照旧通过。
  失败路径也补齐：**发 CAN 释放远端**（否则 `rz` 一直等，提示符回不来，最后还把半截文件删掉），
  **30 秒保持静默**（`failedQuiet`，打字即解除，见 `TestTypingClearsAFailedTransferHoldOff`）——
  原来只静默 2 秒，远端还在要文件时的 ZRPOS 被当成新传输的开头，于是二次弹选目录框；
  失败时把**整段收发记录**写到 `<data>/logs/lrzsz-<time>.log` 并在屏幕上给出路径
  （`TestAFailedUploadKeepsItsExchange`），真机上再失败时这份记录就是证据。
  注：本地 0.12.20 对"旧形状"和"新形状"都能收，所以真机失败点只能靠对方的 `rz --version` 和这份记录定位；
- （2026-12-08）lrzsz 的**收和发**都按真 lrzsz 的帧形状对齐（用户报的三件事：下载到 1024 字节就"ended"、上传完不退出、
  上传的文件时间戳变 1970、以及上传完过一会儿又弹"选择保存目录"）。逐条都是 pty 里对着**真 lrzsz 0.12.20** 抓出来的：
  ① 下载只到 1024 字节：真 `sz` 一整个文件装在**一帧**里，帧内几百个 1024 字节子包，子包结束符 `ZCRCG`（'i'）意思是"这帧还没完"。
  我们读到第一个 `ZCRCG` 就当帧结束了，剩下的当噪声丢掉，于是 320000 字节的传输在 1024 字节处来 ZEOF。
  接收端合并成 `subpacketsCRC`：`ZCRCG` 继续读，只有 `ZCRCE`/`ZCRCQ`/`ZCRCW` 才收尾（`TestRealSZDownloadsToTheChosenFolder` 现在传 320000 字节且逐字节比对）。
  ② 上传完不退出、光标消失、过一会儿弹下载框，是同一个根因的三个表现：发送端按"每 8 KiB 一帧、帧尾 `ZCRCW`、等 ZACK"发，
  真 `rz` 对这种形状**每帧回一次 ZRPOS**，我们当失败、重发、再失败，两轮后报"the peer would not take the file"——`rz` 那边只写了个空文件，
  我们的收尾行（也就是恢复光标的那行）从来没打印过。现在照抄 `sz`：**一帧、1024 字节子包、`ZCRCG` 续、`ZCRCE` 收**，中途不讨 ack，
  由 `ZEOF` 收尾；`ZRPOS` 只在"文件答案"里认（真要重传时才从那里重来）。`waitWindow`/`errRestart`/`Frame.Window` 随之删除。
  ③ 上传时间戳 1970-01-01 08:00:15：ZFILE 描述符里 mtime 要**八进制**，我们写了十进制，`%lo` 读到非法位就停在 `0o17`＝15 秒。
  `File` 补上 `ModTime`/`Mode`，描述符用 `%d %o %o …`（`TestRealRZTakesAnUpload` 现在校验 2021-06-15 12:00 落到对面，200000 字节逐字节一致）。
  ④ "上传完过一会儿弹下载框"：`rz` 收尾的 ZFIN 会重复发，而我们一次传输结束后不留静默窗口，那份尾巴被 `Scan` 当成新传输的开头，
  于是 `accept()` 走成下载、弹出选目录框。现在 `run()` 收尾也进 2 秒静默窗（`settleQuiet`，原来只给取消用），
  `TestLrzszTailAfterATransferStartsNothing` 钉住；失败路径也会 `endBar()` 恢复光标（`TestLrzszBarFailurePutsTheCursorBack`）。
- （2026-11-20）设置页：`settings_dialog_test.go` 钉住回车续行（旧写法会拼成
  `RED: error|fatalGREEN: info`）、每行颜色落到设置、错色名提示、拖拽改尺寸与夹紧、
  控件右端距边沿 ≥ 滚动条宽度、关键词框常显滚动条、Storage 页最矮高度时折叠处被裁剪且可滚到底。

## 1. 架构对照

| 1.x（Wails） | 2.x（mygo） |
| --- | --- |
| `main.go` + `app.go` 服务绑定 | `main.go` 启动 `mygo.App`，`app.go` 是普通 Go 控制器 |
| Vue 组件 + `store.ts` | `ui` 包视图函数（`ui.Column/Row/List/Modal/...`） |
| `xterm.js` + addons | `plugins/terminal`（Ghostty libghostty-vt） |
| Go→JS 事件 + base64 字节管道 | `terminal.Options.Conn` 直接读会话字节流 |
| 前端流控（4MB 暂停 / 1MB 恢复） | `io.Reader` 背压（队列 4MB，满了 SSH 读阻塞） |
| localStorage 设置 | `%APPDATA%\goterm\settings.json` |
| CSS 主题 + xterm 调色板 | mygo 主题 + `terminal.Theme`（Ghostty 主题） |
| vitest 451 例 | Go `testing` + `ui.NewTester` + automation 插件 |

## 2. 功能平替台账

状态：✅ 已平替（本分支已有代码）· 🚧 本轮实施 · ⏸️ 后续阶段 · ⚠️ 需要决策 · ❌ 不再适用

### 2.1 连接、认证与保活（plan.md §2）

| 需求 | 2.x 做法 | 状态 |
| --- | --- | --- |
| 密码 / 私钥 / ssh-agent 三种认证 | `internal/sshx` 原样复用 | ✅ |
| 没存密码 → 拨号前先问 | `hoststore.ErrPasswordRequired` → 原生对话框 → 重试 | 🚧 |
| 私钥口令弹窗、立即重试 | `sshx.ErrPassphraseRequired` → 原生对话框 | 🚧 |
| 只有勾选才落密钥环 | `SetHostSecret` + 对话框"记住"开关 | 🚧 |
| 跳板机口令单独一条 | `ConnectOverrides.ProxyPassword`，`(proxy)` 错误后缀 | 🚧 |
| 跳板机 + 加密私钥弹窗 | 同上，`ProxyPassphrase` | 🚧 |
| 2FA（动态口令追加） | 原生单字段对话框，仅密码认证；缺码有独立哨兵 `ErrTwoFactorRequired`，**重连清空旧码并重新弹窗**；输入框只收数字、上限 8 位 | ✅ |
| 主机密钥 TOFU / 不一致拒连 / forget | `HostKeyStore` 不变；新增 Known hosts 面板 | 🚧 |
| 半开连接 / 握手超时 | `internal/sshx` 不变 | ✅ |
| SSH 保活（keepalive@openssh.com） | `link.go`：默认 **每 15 秒** 一次（`DefaultKeepAlive`）；闲置且不可见才停发。这一层守的是 NAT/负载均衡/sshd `ClientAliveInterval` 这类**连接级**几十秒的空闲预算，故意不跟按键保活的 2 分钟同频 |
| **闲置按键保活（2.2，默认开）** | 连接级探针不碰 shell，`TMOUT` 与"看用户活动"的堡垒机都看不见它。开启后：**行是空的 → 发一个回车**（空行回车只换提示符、不执行任何命令）；**行上有未提交内容 → 什么都不发**（空格看似安全其实会插进命令中间：`rm /tmp` 变成 `rm / tmp`，跑的是没人读过的那条）。**默认每 1 分钟**、不因输出而推迟、传输中完全不发、键击不计入用户活动时钟（红线 8）；行上"不能确定为空"的任何状态（半条命令、按键翻出的历史命令、半个转义序列）一律不动，且每个窗口重新判断——用户一提交（或 Ctrl-C 清行），键击立刻恢复，不会像旧版那样被一个游离的 ESC 永久静默。设置项带开关/间隔/回退。**默认开**：关着的时候用户只是被静默踢下线，没有任何界面提示需要去拨一个开关（2.2.0 的 settings.json 都写着 `"idleNudge": false`，那是旧默认而不是选择，由 `version` 迁移改一次并重写文件）。状态栏常显 `idle key 60s · N sent · next Xs`，把"开关是开的"和"真有字节发出去了"分开 |
| **保活真机失效的三条根因（2.2.0 第五轮）** | ① 每个标签都挂着传输过滤器，而过滤器创建时就把会话标成"传输中"，**永不复位** → 键击在真机上一条都发不出去（测试里的会话没有过滤器，所以一直是绿的）。现在标记跟着 trzsz 的 `SetTransferStateCallback` 和 ZMODEM 的对端走，传输结束立刻归还。② 连接级探针连续 3 次没回音就**主动关闭会话**——堡垒机可以不回复它不认识的全局请求，这个"静默"不能当死亡证明；现在只有传输层报错才算死。③ 窗口失焦被当成"人走了"，闲置窗口一过就停探测、停键击（JumpServer 一小时断开就是这么来的）；现在只有最小化才算。附：`logs/keepalive.log` 记录每次连接参数、每次键击（含被抑制的原因）、每次探针无应答和每次断开原因，1 MB 轮转 | ✅ |
| ~~红线 1「保活绝不发回车」~~ | **用户 2026-11-13 明确改为例外**：仅当行上没有任何未提交字符时才发回车，空格用于有输入时。见 `docs/DECISIONS.md` §B-2 |

### 2.2 渲染、配色与高亮（plan.md §3）

| 需求 | 2.x 做法 | 状态 |
| --- | --- | --- |
| 二进制保真 | 字节直接进 VT，无 base64 往返 | ✅（更短路径） |
| GPU 渲染 | mygo D3D11/Metal/OpenGL，VT 自绘 | ✅ |
| 关键字高亮（MobaXterm filter） | `internal/highlight`：只装饰“不含 ESC 的纯文本行”；`colourSeen` 记住程序是否自己上过色，上过就让位（`vim`/`top`），没上过就照常着色（`cat`/`tail`/`head`/`ps`/`tee`/`less`） | ✅ |
| `grep --color` 不覆盖 | 程序自己设置了前景/背景/反显时，该行不再注入颜色；粗体/下划线仍可叠加 | ✅ |
| 自定义关键字 / `.msyn` 导入 | 内置 shell/bash/syslog/nginx/data/words 规则；自定义关键字走 `highlightWords`，每行 `颜色: 词1|词2`（颜色名或 `#RRGGBB`，不写用默认色，旧格式兼容），设置页逐行编辑、回车续行、即时生效；`.msyn` 导入（设置 → 行为 → Import .msyn…）：按 MobaXterm 的 INI 读入，每色一条大正则，**顶层** `|` 才切分支（组/字符类/转义里的不算），逐条编译、能编的留下、编不过的列出来；UTF-8 优先、否则 Windows-1252 | ✅ |
| 字体只列等宽 | `internal/fonts` 不变，`ui.RegisterFont`/`terminal.Font` | ✅ |
| 单词分隔符可配 | `Options.WordSeparators`（mygo fork）：双击按 Ghostty 的"全分隔符/全非分隔符"规则选词，分隔符列表由应用给出；空=Ghostty 默认；运行中 `SetWordSeparators` 即时生效；双击拖动仍按整词、三击仍选整行。设置 → 行为 里可编辑，默认列表含空格与制表符 | ✅ |
| 自定义背景色 / 主题 | `terminal.Theme` + Ghostty 主题列表 | 🚧 |
| htop/systemctl 撑不满 | VT 自带 reflow + resize | ✅ |
| 块字符粘连 | Ghostty 自绘块/框线，无需开关 | ✅（旧开关取消） |
| 终端状态复位（2.3.x） | View → **Reset Terminal**（`Ctrl+Shift+K`）或标签右键：向模拟器喂入"光标可见 + 退出备用屏幕 + 关鼠标/焦点/括号粘贴 + 清 kitty 键盘标志 + DECSTR"，**不碰滚屏**。全屏程序（堡垒机资产菜单、监控 TUI、被杀掉的 tmux）异常退出时会把模拟器留在隐藏光标、备用屏幕、kitty 键盘标志的状态，症状就是 Ctrl+C 变成 `9;5u`、光标不显示，以前只能关标签 | ✅ |
| 光标形状 | `terminal.Options.Cursor = CursorBar`：竖线而不是方块（方块在 14px 下压住相邻字符，看起来像反色单元格）；程序仍可用 DECSCUSR 改 | ✅ |
| 中文乱码 → GB18030/Big5/Shift_JIS | Go 侧流式转码（`transform.NewReader`），设置改动对已开会话即时生效 | ✅ |
| `cat` 正常、`vim` 乱码 | vim 拿到的字节是对的，是它的 `encoding` 落到了 latin1，把 UTF-8 的续字节（0x80–0x9F）画成 `~E`/`~C`/`~A`；`cat` 只搬字节所以看不出来。**根因是我们自己**：客户端每次连接都替远端塞 `LANG=C.UTF-8`，而 `setlocale` 对这个不存在的 locale 不会回退到主机自己的配置，直接把会话丢进 C 语言环境。现在按 ssh 的规则：本机有 UTF-8 locale 才转发，没有就什么都不发（MobaXterm/OpenSSH 的做法）；env 请求也按 OpenSSH 的顺序放在 `pty-req` 之前；三种结果都写进 `keepalive.log` | ✅ |
| 多字节字符被拆包 | 远端一字符一 `write` 是常态；`encode` 直通 + `highlight` 只插入 SGR，逐字节喂入也不改变任何字节（`TestASplitChineseLineReachesTheTerminalByteForByte`） | ✅ |

### 2.3 键盘与鼠标（plan.md §4）

| 需求 | 2.x 做法 | 状态 |
| --- | --- | --- |
| Ctrl+W/K/T/B 不被应用抢走 | 应用快捷键只用自己的组合；终端优先 | ✅ |
| **点标签后键盘就在终端里** | 每个标签持 `ui.Handle`，切标签即 `Focus()`（控件未显示时排队，显示后生效） | 🚧 |
| 应用命令 Ctrl+Shift+… | mygo 菜单加速键 | 🚧 |
| 快捷键不向会话多发字符 | 菜单/Shortcut 先于终端消费 | ✅ |
| 选中即复制 | `terminal.CopyOnSelect` | 🚧 |
| 多行粘贴确认 | `Options.OnPaste`（`paste.go`）：先剥终端控制序列（SGR/CSI/OSC/DCS，连同被截断的半个序列）；多行弹**可编辑的多行文本框**——里面就是将要发送的全文（旧版只给首行预览，等于让用户批准三行却只看见一行），勾选项「逐行去掉行尾空格 + 去掉末尾空行」默认开启（末尾空行会被 shell 当成一条命令跑掉；行尾空格会混进命令里）；发送前把 CRLF/LF 统一成**单个 CR**——否则每个换行被终端读成两次回车，每两行之间多跑一条空命令；**Paste 是默认按钮，回车即粘贴**（按钮持有键盘；文本框故意不抢焦点，因为在那里回车必须是换行）；干净单行走终端自己的快速路径；**对话框关闭（Paste/Cancel/Escape 任一条路）都把键盘还给终端**，否则会"窗口看着活着、鼠标能用、敲键没反应"，得点一下才恢复 | ✅ |
| 终端 paste 接管 | 原生剪贴板，`OnPaste` | ✅ |
| **粘贴键 Ctrl+Shift+V，Ctrl+V 归程序** | `paste_keys.go`：Windows 上 mygo 默认的 `Ctrl+V → 可执行粘贴` 被覆盖为无绑定（vim 块选择可用），`Ctrl+Shift+V` 粘贴，Shift+Insert 保留；macOS 用 Command+V | ✅ |
| TUI 右键归程序，Shift+右键本地菜单 | Ghostty 默认行为 | ✅ |
| OSC 52 复制（只写不读） | `NoClipboardWrite=false` + `ClipboardRead=Deny` | ✅ |
| Shift+拖选复制 | Ghostty 选择模型 | ✅ |
| Ctrl+滚轮缩放 | 终端内置 | ✅ |
| Ctrl+Shift+F 搜索 | `Terminal.Search/SearchNext/SearchPrevious` + `ui.FindBar` | 🚧 |

### 2.4 标签与会话（plan.md §5）

| 需求 | 2.x 做法 | 状态 |
| --- | --- | --- |
| 多标签、每标签独立会话 | `[]*Tab`，每标签一个 `terminal.Terminal` | 🚧 |
| Duplicate 不二次登录 | `Manager.Duplicate` 不变 | 🚧 |
| 连接引用计数 / 最后标签才关 | `internal/sshx/link.go` 不变 | ✅ |
| Reconnect | 用原 Config 重连，**终端不重建**：每个标签一个 `tabScreen`（终端整个生命周期只读它一个对象），重连只把后面的会话换掉，滚屏历史原样保留、新 shell 的提示符接在下面；重连时向模拟器喂一次复位序列，免得新 shell 继承旧程序的光标/键盘模式 | ✅ |
| ad-hoc 会话 Reconnect 置灰 | 无 hostID 时禁用菜单项 | ✅ |
| 拖拽调整标签顺序 | 自定义标签栏 + `Dragged()` 换位 | ✅ |
| 标签的选中态 | 条带是 `Surface`，选中的标签填 `Background`（=终端底色）+ 加粗 + 正文色，其余透明 + 灰字；悬停 `SurfaceHover`、拖动中 `SurfacePressed`。以前选中和未选中都是 `Surface`，全是同一个颜色，点一下看不出来 | ✅ |
| **大输出内存涨到 1G** | 终端滚动回看有字节上限；Conn 队列 4MB 满即停读 SSH（TCP 背压） | 🚧 |
| 滚动回看可设 | 改为 **MB**（默认 8 MB，1–64），因为 Ghostty 按字节计 | 🚧 |
| 断线后 `session is closed` 刷屏 | 状态栏/标签状态单一载体，不往终端写 | 🚧 |
| 断开条不被 toast 遮挡 | 原生布局，断开条固定在终端上方 | 🚧 |

### 2.5 文件传输（plan.md §6）

| 需求 | 2.x 做法 | 状态 |
| --- | --- | --- |
| trzsz（trz/tsz）拦截 + 进度 | `transferConn` 用 `trzsz-go` 的 `TrzszFilter` 包住 SSH 字节流；进度条由过滤器画进终端 | ✅ |
| ZMODEM `rz`/`sz` | `internal/zmodem` 纯 Go 实现（hex/bin 头、CRC16、ZFILE/ZDATA/ZEOF、ZRINIT/ZRPOS 握手），方向在首帧判定，`sz` 下载先等远端宣告、`rz` 上传改由本机发起并按对端应答切方向；真实 SSH 下两个方向都已通过（`TestLrzszUpload`、`TestLrzszDownload`），传输期终端暂不渲染、进度写回屏显队列 | ✅ |
| 拖文件进终端即上传 | `ui.DroppedFiles` + SFTP 上传 | ✅ |
| 原生文件选择框 | mygo 桌面 API（`mygo.Dialog`） | ✅ |
| 路径限制 / `../` 消毒 | `internal/sftpx` 不变 | ✅ |
| 取消不报错 | 原生对话框取消语义 | ✅ |
| SFTP 面板 | `internal/sftpx` + 原生列表；侧栏左下角有「SFTP sessions」列表，双击会话即在其终端右侧打开文件面板，分隔条拖动时终端随之收窄 | ✅ |
| SFTP 拖拽上传 | 把本地文件拖到文件面板上即上传到面板当前目录（拖到终端上同样上传），拖动经过时面板描边并提示目标目录 | ✅ |
| 传输中不插字节（红线 4） | 传输期间终端字节由过滤器独占，UI 不插手 | ✅ |

### 2.6 界面、主题与设置（plan.md §7）

| 需求 | 2.x 做法 | 状态 |
| --- | --- | --- |
| 侧栏主机列表（搜索/分组/双击连接） | `ui.SearchField` + `ui.Sidebar` | 🚧 |
| 深/浅色主题 | mygo 跟随系统 + `terminal.Theme` | 🚧 |
| 标题栏跟随主题 | 原生窗口，系统处理 | ✅ |
| 设置面板分页 | `ui.Tabs` + `ui.Modal`，右下角把手拖拽改尺寸（`settingsWidth`/`settingsHeight`），三页共用滚动容器 | ✅ |
| 块字符开关 | 取消（Ghostty 自绘） | ❌ |
| 远端编码 | 设置 → 编码，Go 转码（即时生效） | ✅ |
| 状态栏（版本/平台/凭据后端） | 底部状态栏 | 🚧 |
| 不啰嗦的 toast | `c.Toast` 只在必要时 | 🚧 |
| 设置即时生效并持久化 | `settings.json`，终端 `SetFont/SetTheme` | 🚧 |
| Scrollback / Session log 设置 | 见 §2.4 | 🚧 |
| 状态目录可改 | `internal/appdir` 不变，原生目录选择 | ✅（下次启动生效） |

### 2.7 主机资产、凭据与安全（plan.md §8）

| 需求 | 2.x 做法 | 状态 |
| --- | --- | --- |
| `hosts.json` 不含密码 | 不变 | ✅ |
| Windows 凭据管理器 / 密封文件 | 不变 | ✅ |
| 导入导出（scrypt+AES-GCM） | 不变；原生保存/打开对话框 | ✅ |
| 导入幂等、缺密码不清本地 | `hoststore.Import` 不变 | ✅ |
| `.ppk` / `.pub` 明确报错 | 不变 | ✅ |
| 密码永不进 UI 进程 | 原生 UI 与 Go 同进程，仍不落盘、不写日志 | ✅ |

### 2.8 输入法与本地化（plan.md §9）

| 需求 | 2.x 做法 | 状态 |
| --- | --- | --- |
| TUI 里输入法红叉 | WebView2 特有；终端插件用系统 IME 在光标处组字 | ✅（架构性消除，待真机确认） |
| 切标签后 Shift+Alt 切不回中文 | 同上 | ✅（待真机确认） |

### 2.9 工程、测试与打包（plan.md §10）

| 事项 | 2.x 做法 | 状态 |
| --- | --- | --- |
| Go 测试（SSH 栈等 8 包） | 保留 | ✅ |
| 前端 451 例 | 删除，改为 Go + `ui.NewTester` | 🚧 |
| GUI 冒烟脚本 | 改为 automation 插件（`plugins/automation`） | ⏸️ P5 |
| 发布流水线 | `mygo build -platform windows/amd64` + 上传 Release | ⏸️ P5 |
| NSIS 安装包（旧 ❌） | `mygo build` 自带 Windows installer，可补上 | ⏸️ P5 |
| 仓库卫生 | 不提交 `.toolchain/`、`bin/`、`out/` | ✅ |

## 3. 关键机制（实现约定）

### 3.1 终端焦点（需求 1）

- 每个 `Tab` 持有 `ui.Handle`；终端元素 `.Bind(&tab.Focus)`。
- 切标签、重连完成、窗口重新获得键盘时调用 `tab.Focus.Focus()`。
- 只有"用户显式切换标签"才抢焦点；设置/对话框关闭后优先还焦点给终端。
- 验收：自动化脚本点标签 → 打字 → 会话收到字节；`ui.NewTester` 覆盖 `Focused()` 状态。

### 3.2 内存上限（需求 2）

三层限制，缺一不可：

1. **VT 滚动回看**：`terminal.Options.Scrollback` 字节上限（默认 8 MB）。
2. **管道背压**：SSH 输出 → 4 MB 有界队列 → 终端 `Read`；队列满时读取 goroutine 阻塞，SSH 窗口关闭，远端停止发送。
3. **无 WebView**：不再有 Chromium 堆、JS 字符串、IPC 队列的重复拷贝。

验收：向会话灌 200 MB 输出，进程工作集增长不超过 队列 + scrollback + 常量；`runtime.ReadMemStats` 断言在 `attach_test.go`。

### 3.3 日志（需求 3）

- 复用 `internal/sshx/sessionlog.go`：`%APPDATA%\goterm\logs\goterm-<时间>-<目标>.log`。
- 记录的是**服务器原始字节**（转码前），与终端显示内容在 UTF-8 模式下逐字节一致。
- 开关对已开会话即时生效；默认关闭；路径显示在状态栏/设置里。

### 3.4 转码

- `internal/encode` 提供 `utf-8`（直通）、`gb18030`、`big5`、`shift_jis`。
- 用 `transform.NewReader` 包在会话字节流上，跨 read 边界安全；非法序列替换为 U+FFFD，不吞字节。
- 输入始终按 UTF-8 发送（与 1.x 相同）。

## 4. 分阶段计划

| 阶段 | 内容 | 验收 |
| --- | --- | --- |
| **P0 骨架**（本轮） | 模块换 mygo、原生窗口、侧栏 + 标签 + 终端、密码/口令/OTP 提示、焦点、背压、日志、基础设置 | `go build` + `go test` 全绿；真实 SSH 会话可输入、可滚动、日志落盘 |
| P1 主机完整性 | 主机编辑/删除/分组、跳板机、Known hosts 面板、导入导出、原生文件对话框 | 主机 CRUD 与 1.x 等价 |
| P2 SFTP | 面板、上传/下载、拖拽上传、路径安全 | 与 1.x SFTP 行为一致 |
| P3 传输 | trzsz/tsz、rz/sz（Go 实现）、进度条、输入闸门 | 大文件 md5 一致、无乱码 |
| P4 体验对齐 | 搜索条、标签拖拽排序、右键菜单、快捷键、状态栏、编码切换、字体列表 | 与 1.x 操作路径逐项对照 |
| P5 工程收尾 | `ui.NewTester` 测试、automation E2E、`mygo build` 发布流水线、README/plan 更新 | tag 触发 Actions 产出 exe + 校验和 |

## 5. 验证方式

```powershell
go test ./...
go vet ./...
gofmt -l .
go tool mygo build          # 或 wails 替代品：mygo build
```

Linux 开发机上一条命令替代前三行：`./build/test.sh`（内含终端引擎的 pango 冲突规避，
见 §0.1 的说明）。

- 纯逻辑：Go 单元测试（SSH、存储、设置、转码、背压）。
- 视图：`ui.NewTester` 点击/输入/断言文本与焦点。
- 真机：启动 exe，连接本地 `sshtest`，切标签打字、`cat` 大文件看内存、检查日志文件。

## 6. 需要决策/说明的差异

1. **关键字高亮**：VT 模拟器没有逐行改色接口，因此在字节流层注入 SGR，但把边界写死在实现里：
   只处理不含 ESC 的纯文本行；备用屏幕（`?1049`/`?1047`/`?47`）、绝对光标定位（`H`/`f`）和
   程序自己选的 SGR 不再是"一律不碰"，而是看 `colourSeen`——程序在这块屏上选过前景/背景色
   就让位（`vim`/`top`/`nano`），没选过就照常着色；反显只让位它所在的那一行（`less` 的搜索
   结果就是反显）。因此 `cat`/`tail`/`head`/`ps`/`tee`/`top -b` 会着色，`less` 看纯文本也着色；
   `vim`/交互式 `top` 保持原样，`less -R` 看自带颜色的文件也让位。`.msyn` 导入仍待做。
2. **滚动回看单位**：Ghostty 按字节，不再按行；默认 8 MB。
3. **设置迁移**：旧 localStorage 设置不迁移，升级后回默认值。
4. **trzsz/ZMODEM**：已接 `trzsz-go` 的 `TrzszFilter`（`transfer.go`），关掉了它的 Windows 控制台协议改写（我们不是 ConPTY），
   下载默认落到 `%APPDATA%\goterm\downloads`；上传弹原生文件选择框。
5. **调试代理/本机路径**：一律不进仓库；`.toolchain/`、`out/`、`bin/` 在 `.gitignore`。
