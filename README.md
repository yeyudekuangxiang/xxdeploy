# xxdeploy 发布编排器

在本地电脑上把 .NET 应用发布到 Linux 服务器的过程（拉取代码 → dotnet 发布 → 打包 → 上传 → 解压到暂存目录 → 预览覆盖 → 备份 → 停止服务 → 覆盖 → 启动服务 → 检查状态与日志 → 健康检查）做成流程，一步一步执行，也可以自动执行。每一步显示将执行的命令、实时输出、中文说明、退出码和耗时，全部记录可回看、可下载。

- 两种形态，功能和页面完全相同，共用数据目录：
  - **桌面版**：Windows、macOS 客户端（[Wails v3](https://github.com/wailsapp/wails)），双击打开；
  - **浏览器版**：单个可执行文件，启动后在浏览器中打开页面，Windows、macOS、Linux 都能用。
- Go 后端内嵌 Vue 3 页面，只监听 `127.0.0.1`。
- 步骤从预置操作中选择（如“dotnet / 发布”“服务 / 启动服务”），只需填参数；每个操作内置结果判断，并用中文说明执行前后的情况，例如列出发布生成的文件、打包后的包路径与 SHA-256、覆盖时变化的文件。
- 不用关心本机目录：每次执行在 `工作目录/<执行ID>/` 下拉取代码、发布、打包，互不影响。步骤会产生变量（如拉取代码产生 `WorkProject`，dotnet 发布产生 `PublishDir`），后面的步骤直接从下拉中选择变量名。
- 服务器、代码仓库（SVN / Git）单独管理，账号密码加密保存；流程里只选择服务器和仓库。
- 严格按顺序执行：主按钮是「执行下一步」，看完上一步的结果再继续；也可以点「自动执行」，每步成功后倒计时 5 秒自动执行下一步，需要确认的步骤仍要人工确认。
- 日志实时输出：日志窗口大小固定，超出时滚动，执行中自动滚动到最新一行；向上翻看时暂停滚动并提示有多少行新日志。
- 目标服务器不安装任何东西：只用系统已有的 `sshd`、`systemd`、`sudo`、`tar`、`rsync`（没有时用 `cp`）。

设计见 [docs/技术方案.md](docs/技术方案.md)。

## 下载

在 GitHub 仓库的 Releases 页面下载（`<版本>` 如 `0.5.0`）：

| 文件 | 说明 |
|---|---|
| `xxdeploy-<版本>-macos-universal.zip` | macOS 桌面版，Apple 芯片与 Intel 通用，需要 macOS 12 及以上 |
| `xxdeploy-<版本>-windows-amd64-setup.exe` | Windows 桌面版安装程序：安装到 `C:\Program Files\yeyudekuangxiang\xxdeploy`（需要管理员权限），创建开始菜单和桌面快捷方式；系统没有 WebView2 运行时时自动下载安装 |
| `xxdeploy-<版本>-windows-amd64-portable.zip` | Windows 桌面版免安装：解压后运行 `xxdeploy.exe`。需要系统已有 WebView2 运行时（Windows 11 自带，Windows 10 一般已随 Edge 安装） |
| `xxdeploy-web-<版本>-<系统>-<架构>.tar.gz` / `.zip` | 浏览器版：linux/amd64、linux/arm64、darwin/arm64、darwin/amd64、windows/amd64 |
| `SHA256SUMS.txt` | 所有文件的 SHA-256 校验值 |

程序没有购买代码签名证书，第一次打开时系统会拦截：

- **macOS**：解压后把 `xxdeploy.app` 拖到「应用程序」，执行 `xattr -dr com.apple.quarantine /Applications/xxdeploy.app` 后再打开；或者先双击一次，再到「系统设置 → 隐私与安全性」点「仍要打开」。
- **Windows**：SmartScreen 提示“Windows 已保护你的电脑”时，点「更多信息 → 仍要运行」。

## 桌面版

桌面版的窗口里就是浏览器版的页面：程序启动时在本机随机端口上启动同一个服务（同样只监听 `127.0.0.1`、需要访问令牌），窗口自动登录。

- **数据目录**：与浏览器版相同，默认 `~/.xxdeploy`（Windows 上是 `C:\Users\<用户名>\.xxdeploy`），在两种形态之间切换不需要迁移数据。两者不能同时打开同一个数据目录，后打开的一方会提示“数据目录正被另一个 xxdeploy 使用（进程 N）”，退出另一个即可。桌面版已经打开时再次打开，只会激活已有的窗口。卸载桌面版不会删除数据目录。
- **下载**：下载日志、导出流程时弹出系统的保存对话框，默认位置是「下载」文件夹。
- **在浏览器中打开**：左侧栏底部的「在浏览器中打开」（macOS 的「文件」菜单里也有）用系统浏览器打开同一个服务，方便多开标签页。浏览器里的页面由桌面版提供，退出桌面版后就不能用了。
- **设置页**：多了「打开数据目录 / 日志目录 / 工作目录」，在访达或资源管理器中打开。设置中的「本地监听地址」只对浏览器版生效，桌面版每次启动自动选择空闲端口。
- **环境变量**：macOS 上从访达、程序坞打开的应用拿不到终端里设置的环境变量。桌面版启动时会运行一次登录 shell（和打开终端时一样），读取 `PATH` 以及 `~/.zprofile`、`~/.zshrc` 中 `export` 的变量，所以 Homebrew 安装的 svn、`/usr/local/share/dotnet` 下的 dotnet、`SVN_PASSWORD` 这类凭据变量都能用。Windows 上用 `setx` 或「系统属性 → 环境变量」设置。修改后重新打开 xxdeploy 生效。
- **退出**：关闭窗口即退出（macOS 上 ⌘Q 也一样）。有执行正在进行（步骤执行中、等待确认或自动执行倒计时）时会先确认：退出会中断正在执行的步骤，重新打开后可以重试。
- **菜单与快捷键**：macOS 菜单为中文，⌘R 重新载入页面，⌘+ / ⌘- 缩放；Windows 上没有菜单栏，按 F5 或 Ctrl+R 重新载入。
- **运行日志**：桌面版没有终端窗口，运行日志写在数据目录下的 `xxdeploy-desktop.log`（超过 5 MB 时轮换）。启动失败（例如数据目录被占用）时，窗口里显示原因和日志位置。

需要指定数据目录时从终端启动并带上参数，例如 `/Applications/xxdeploy.app/Contents/MacOS/xxdeploy -data ~/xxdeploy-data`，或 `xxdeploy.exe -data D:\xxdeploy-data`。

## 构建

需要 Go（版本见 `go.mod`，设置 `GOTOOLCHAIN=auto` 时会自动下载）和 Node.js 20.19+。

### 浏览器版

```bash
make all          # 构建前端并编译 bin/xxdeploy（前端产物内嵌进二进制）
make dist         # 交叉编译 Windows / Linux / macOS
make test         # go vet + 单元测试（含 -race）+ 前端类型检查
make e2e          # 端到端测试，需要 Docker
```

没有 make 时：

```bash
cd web && npm install && npm run build && cd ..
go build -o bin/xxdeploy .
```

### 桌面版

另外需要 wails3 命令行工具：`go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`。

- macOS 版只能在 macOS 上构建，需要 Xcode 命令行工具（`xcode-select --install`）。
- Windows 版不需要 CGO，在 macOS、Linux 上也能交叉编译。生成安装程序需要 NSIS：Windows 上 `winget install NSIS.NSIS`，macOS 上 `brew install makensis`。

```bash
make desktop                   # 当前平台：macOS 生成 build/bin/xxdeploy.app，Windows 生成安装程序
make desktop-universal         # macOS 通用版 .app（Apple 芯片 + Intel，发布用）
make desktop-windows           # Windows 可执行文件 build/bin/xxdeploy.exe
wails3 task windows:package    # Windows 安装程序 build/bin/xxdeploy-amd64-installer.exe
wails3 task run                # 构建并运行当前平台的桌面版（Windows 上没有 make 时也用 wails3 task）
```

- 桌面版产物都在 `build/bin/`，不会覆盖浏览器版的 `bin/xxdeploy`。构建时会先构建前端。
- 两种形态由构建标签区分：普通的 `go build .` 得到浏览器版，桌面版用 `-tags desktop,production` 编译（见 `build/*/Taskfile.yml`）。
- 程序显示的版本号用 `VERSION=0.5.0` 指定（`make desktop VERSION=0.5.0`）。安装程序、`Info.plist` 等文件里的版本号用 `go run ./scripts/setversion 0.5.0` 修改，发布工作流会自动执行这一步。

## 运行浏览器版

```bash
./bin/xxdeploy                 # 默认数据目录 ~/.xxdeploy，监听 127.0.0.1:5080，自动打开浏览器
./bin/xxdeploy -listen 127.0.0.1:5090 -data D:/xxdeploy-data -no-browser
```

启动后终端会打印带访问令牌的链接，打开它即可登录（令牌保存在数据目录的 `token` 文件，可在设置页重新生成）。

| 参数 | 说明 |
|---|---|
| `-data` | 数据目录：`xxdeploy.db`（服务器、代码仓库、流程、执行历史、设置）、`secret.key`（加密密码用的密钥）、`token`、`logs/<执行ID>/`、`work/`（每次执行的工作目录与代码仓库缓存，可在设置页改到其他位置） |
| `-listen` | 监听地址，只允许回环地址；优先于设置页（桌面版不指定时自动选择空闲端口） |
| `-no-browser` | 不自动打开浏览器（只用于浏览器版） |
| `-dev` | 开发模式，允许 Vite 开发服务器访问接口 |
| `-version` | 显示版本 |

备份数据目录时请连同 `secret.key` 一起备份，否则已保存的服务器和仓库密码无法解密。

## 使用流程

1. **服务器 → 添加服务器**：填写地址、端口、登录用户，选择登录方式：
   - 账号密码：密码加密保存在本机；
   - 私钥：私钥文件路径，或直接粘贴私钥内容（可带口令）；
   - 本机 SSH 密钥：ssh-agent，或 `~/.ssh` 下的 `id_ed25519` / `id_ecdsa` / `id_rsa`。

   再选择 **sudo** 的方式（停止 / 启动服务、覆盖应用目录，以及命令里写的 sudo 都会用到）：
   - 免密（默认）：服务器上已为登录用户配置免密 sudo（sudoers 中的 `NOPASSWD`），见下文「目标机 sudoers 示例」；
   - 使用登录密码 / 单独的 sudo 密码：不能改服务器配置时用这两种。sudo 需要密码时由 xxdeploy 自动输入，密码加密保存，不出现在命令行和日志里。

   点击 **测试连接**。首次连接会显示服务器的主机指纹，与管理员核对后点 **信任**。之后指纹变化会直接拒绝连接。设置了 sudo 密码时，测试连接会验证一次密码。
2. **代码仓库 → 添加 SVN / Git 仓库**：填写仓库地址（SVN 一般是 `.../trunk`），选择登录方式：
   - 无需认证 / 本机凭据：公开仓库，或使用本机已保存的凭据（svn 缓存、git 凭据管理器、ssh-agent）；
   - 账号密码：Git 也可以填访问令牌，密码加密保存，拉取时不出现在命令行和日志中；
   - SSH 私钥（Git）：`git@...` 或 `ssh://` 地址使用指定的私钥文件。

   点击 **测试连接**：SVN 显示最新版本，Git 显示分支和标签。页面顶部会提示本机是否安装了 svn、git。
3. **发布流程 → 新建流程 → 从模板：Linux .NET 发布（SVN / Git）**：选择服务器，在第 1 步「拉取代码」中选择代码仓库（只有一个时自动选上），再按需修改变量 `AppName`、`AppDir`（应用目录，默认 `/var/www/{{AppName}}`）、`ServiceName`（服务名，默认 `{{AppName}}.service`），以及「解压到暂存目录」中的保留文件（覆盖时不动的文件，默认 `appsettings.Production.json`）。不需要填写任何本机目录。
4. 需要调整步骤时，点 **添加步骤**，先选工具再选操作（如“dotnet / 发布”），填写参数：
   - 源码目录、打包目录、本地文件等参数是下拉框，列出前面步骤产生的变量（`WorkProject`、`PublishDir`、`PackageFile`……），新建时自动选上最近的一个；
   - 「dotnet 发布」的项目文件写相对路径或留空自动查找（选唯一的 Web 应用）；拉取过一次代码后可以直接从仓库中的项目里选择；
   - 每个产生变量的步骤在弹窗底部显示变量名，可以改名；流程编辑页的「步骤产生的变量」表列出所有这类变量和它们的位置。
5. 点 **校验**、**试运行**（只显示解析后的命令）、**预检**（检查本机 svn/git/dotnet、工作目录、代码仓库能否访问、SSH 登录、目标机命令和磁盘、服务单元、.NET 运行时版本；自定义远程命令里用到的命令和工作目录是否存在；以及每条 sudo 命令——包括自定义远程命令里写的 sudo——执行时是否真的免密，未授权时给出建议的 sudoers 配置）。
6. 点 **执行**，进入执行详情页：
   - 页面顶部的状态条一句话说明现在怎样（正在执行哪一步、上一步的结果、失败原因、倒计时），要点的按钮也在状态条右侧：依次为「开始执行」「执行下一步：N. 步骤名」。看完当前步骤的输出再点下一步，不能跳步；
   - **自动执行**：点「自动执行」（执行中可点「转为自动执行」），每步成功后显示「5 秒后执行：N. 步骤名」，倒计时结束自动执行下一步。倒计时中可以点「立即执行」或「取消自动执行」。需要确认的步骤倒计时结束后照常弹出确认框，确认后才执行；步骤失败、被停止或选择「暂不执行」时自动执行结束。自动执行在后台进行，关掉页面也会继续；
   - 停止服务、覆盖、启动服务会弹出确认框，列出将执行的命令，确认记录写入该步日志；
   - 步骤失败或被 **停止** 后，主按钮变成「重试」；不想继续时点 **结束执行**（也在右上角「⋯」菜单里，菜单里还有预检、下载全部日志、查看流程配置）；
   - 同一流程同一时间只有一个未结束的执行，流程列表上会显示「继续执行」；
   - 日志窗口填满页面下方、大小固定，输出多时出现滚动条；停在底部时自动滚动到最新一行，往上翻看时暂停，右下角提示“有 N 行新日志，回到底部”。可切换“当前步骤 / 全部步骤”，「下载日志」下载当前显示的范围；
   - 命令的标准错误标为「stderr」，只在失败的步骤中标红。docker compose、git、dotnet 等工具把进度和提示写到 stderr，不代表出错，步骤成败只看退出码；
   - 右上角「执行信息」里有执行 ID、触发人、开始 / 结束时间，以及可以复制的工作目录路径，里面是拉取的代码（`workproject`）、发布输出（`publish`）和包文件（`package.tar.gz`）。
7. **执行历史** 中按流程、状态、是否结束筛选，回看每一步的命令和输出。

### 工作目录

```text
<工作目录>/                     默认 <数据目录>/work，设置页可改
├── .repos/<仓库ID>/            代码仓库在本机的缓存，只有第一次完整下载，之后只更新变化的部分
├── 20261221-134807-80d1/       一次执行（目录名 = 执行 ID，也就是这次发布的唯一标识）
│   ├── workproject/            拉取代码 → WorkProject
│   ├── publish/                dotnet 发布 → PublishDir
│   └── package.tar.gz          打包 → PackageFile
└── 20261221-134831-7319/       下一次执行，互不影响
```

每个流程保留最近 5 次执行的工作目录，更早的在新建执行时自动删除（设置页可改，0 表示不删除）。执行日志不在这里，历史照常可查。

### 预置操作

| 工具 | 操作 |
|---|---|
| SVN | 拉取代码（选择代码仓库，可指定版本）；更新指定工作副本（旧版，只用于已有步骤） |
| Git | 拉取代码（选择代码仓库，可指定分支、标签或提交，支持子模块） |
| dotnet | 发布、编译、测试（选择源码目录，项目可自动查找） |
| 打包 | 打包为 tar.gz（内置实现，支持排除规则） |
| 上传 | 上传文件（先写临时文件再改名，校验 SHA-256） |
| 远程文件 | 解压到暂存目录、预览覆盖、备份应用目录、覆盖到应用目录 |
| 服务（systemd） | 停止服务、启动服务、检查服务状态、查看服务日志 |
| 健康检查 | HTTP 健康检查（经 SSH 连接从服务器本机请求） |
| 自定义命令 | 本地命令、远程命令（可以共享本次发布的 SSH 会话，见下文） |

### 共享 SSH 会话

同一次发布中，远程步骤默认共用一个 SSH 连接，只在第一个远程步骤登录一次。共享会话的「远程命令」之间还继承之前共享步骤结束时的当前目录和 `export` 的环境变量（`unset` 也会传下去），就像在同一个终端窗口里接着执行。

每个远程步骤（远程命令和上传、停止服务等预置操作）的设置里都有「独立 SSH 会话」：勾选后这一步单独登录，从登录时的目录和环境开始，执行完就断开。流程编辑页的步骤列表在「在服务器上」后面标出「共享 SSH」或「独立 SSH」（鼠标悬停有说明）；执行日志中，共享的步骤显示「使用本次发布的共享 SSH 连接」，单独登录的步骤显示「连接服务器」。

- 只传递当前目录和 `export` 的环境变量。没有 `export` 的 shell 变量、函数、别名、`set -e` 这类选项不会传下去，要在后面用的变量请 `export`。
- 每一步仍是单独的远程进程：超时、停止照常生效；`exit`、`set -e` 失败只结束这一步，目录和环境变量照样传给下一步。步骤被停止或超时时，保持上一步的状态。
- 共享连接空闲 10 分钟后断开，下次使用时自动重新连接，目录和环境变量不受影响。本次发布结束时一起丢弃，下一次发布从头开始。
- 预置的远程步骤（上传、停止服务、覆盖等）默认使用这个共享连接，但每条命令都从登录时的目录和环境变量开始，不继承远程命令里的 `cd`、`export`。它们只用绝对路径，并按工具的输出判断结果，继承 `LANG`、`PATH` 等可能改变输出或执行的程序。
- 目录和环境变量只保存在 xxdeploy 内存中，不写入数据库，也不在服务器上留文件；经 SSH 连接的标准输入传给下一步，不出现在命令行和日志里。xxdeploy 重启后从登录时的状态开始，日志中会提示。
- 需要目标机上有 `awk` 和 `od`（几乎所有 Linux 都有），预检会检查。
- 1.0.1 及以前创建的远程命令步骤保持独立会话，需要时在步骤设置中取消勾选「独立 SSH 会话」。

### 模板中的安全设计

- “覆盖并列出变化”的前置步骤是“备份当前版本”和“停止服务”，本次执行中两者都成功后才能覆盖；覆盖前还会再检查服务确实已停止。
- 覆盖不删除应用目录中多出的文件（日志、上传文件等）；“保留文件”在解压后就从暂存目录移除，目标机上的同名文件不会被覆盖。
- 启动服务后等到 active (running)，再观察 3 秒，期间崩溃或反复重启都判为失败，并自动显示服务日志。
- 目标机没有 rsync 时，预览和覆盖自动改用逐个比较和 `cp -av`。

### 变量

- 在参数中写 `{{名称}}`，变量值可以引用其他变量。内置变量：`WorkDir`（本次执行的工作目录）、`ExecutionId`、`ExecutionTime`、`PipelineName`、`Target.Name`、`Target.Host`、`Target.Port`、`Target.User`（来自所选服务器）。
- 应用目录、服务名、保留文件是步骤的参数，流程上只选择服务器。几个步骤用同一个值时引用流程变量（模板中为 `AppDir`、`ServiceName`），改一处即可；新建「停止服务」等步骤时，服务名和应用目录沿用前面步骤中的值。
- 步骤产生的变量：拉取代码 `WorkProject`、dotnet 发布 `PublishDir`、打包 `PackageFile`、上传 `RemotePackage`、解压 `RemoteStageDir`。同一个变量在每次执行中解析为该次执行自己的路径。校验会检查引用它的步骤是否排在产生它的步骤后面、产生它的步骤是否被禁用。
- 远程命令中的变量自动做 shell 转义；需要原样插入时写 `{{名称|raw}}`。本地命令不经过 shell，参数先切分再替换变量。
- 敏感变量（如 SVN 密码）只能来自环境变量或设置页的密文凭据，在页面、日志文件和下载内容中显示为 `***`。环境变量需在启动 xxdeploy 之前设置。

### 目标机 sudoers 示例

`sudo -n` 遇到需要密码时会直接失败而不是挂起。按模板默认值，为 deploy 用户只授权必要的命令（路径以目标机 `command -v` 结果为准；流程编辑页的 **预检** 会按实际配置生成建议）：

```sudoers
# /etc/sudoers.d/xxdeploy-myapp  （用 visudo -f 编辑）
deploy ALL=(root) NOPASSWD: /usr/bin/systemctl stop myapp.service, \
                            /usr/bin/systemctl start myapp.service, \
                            /usr/bin/cp -a /var/www/myapp /var/backups/myapp-*, \
                            /usr/bin/rsync -a --checksum --itemize-changes /tmp/myapp-upgrade/stage/ /var/www/myapp/
```

读取 `journalctl` 需要 deploy 用户在 `systemd-journal`（或 `adm`）组中。

登录用户在 sudo（或 wheel）组里也一样要加这些免密规则：组里的 `ALL=(ALL:ALL) ALL` 需要密码，xxdeploy 用 `sudo -n` 执行时会直接失败。`/etc/sudoers.d/` 中的规则排在 sudoers 的最后，优先于组的规则。预检会按匹配到的规则判断是否真的免密，不会因为“sudo 组允许执行”就显示通过。

### 不能修改服务器时：自动输入 sudo 密码

在「服务器」页面把 sudo 设为「使用登录密码」（账号密码登录、sudo 要输入的就是登录密码时）或「单独的 sudo 密码」，流程里的命令不用改：

- sudo 需要密码时由 xxdeploy 自动输入。密码经 SSH 连接交给服务器上的 sudo，不出现在命令行（`ps` 看不到）、环境变量、临时文件和日志里；
- 命令的输入输出不受影响：`echo x | sudo tee 文件` 照常工作，读标准输入的命令不会读到密码；sudoers 中的免密规则照常生效；
- 密码错误时立即失败，每个步骤只尝试一次，避免账号被锁定。之后的步骤不会自动继续，改好密码后点「重试」；
- 预检和测试连接会用这个密码验证一次，并逐条确认 sudoers 允许执行这些命令。

只对步骤命令里直接写的 sudo 有效。命令调用的脚本、`sh -c '…'`、`xargs` 里面的 sudo 拿不到密码；这种情况把 sudo 写在外面（`sudo ./deploy.sh`），或者改用免密配置。

## 从 1.0.x 升级

直接用新版本打开原数据目录即可，旧格式的流程在读取时自动转换。

- 已有服务器的 sudo 方式都是「免密」，与原来相同；需要时在「服务器」页面改为使用登录密码或填写 sudo 密码。
- 已有的远程命令步骤保持独立 SSH 会话，行为不变；新建的远程命令默认使用共享会话。
- 从 1.0.2 及以前升级到 1.0.3：已有的预置远程步骤（上传、停止服务等）改为使用本次发布的共享连接，不再每步登录；需要单独登录的步骤在步骤设置中勾选「独立 SSH 会话」。
- 从 1.0.3 及以前升级到 1.0.4：流程「部署目标」中的应用目录、服务名、保留文件移到步骤里，打开时自动转换，执行的命令与原来相同：应用目录、服务名变为流程变量 `AppDir`、`ServiceName`（步骤中的 `{{Target.AppDir}}`、`{{Target.ServiceName}}` 改为引用它们），保留文件写入「解压到暂存目录」，「覆盖并列出变化」检查的服务填为 `{{ServiceName}}`。保存过的流程再用 1.0.3 打开时，保留文件和覆盖前的服务检查不起作用。
- 预检现在也检查自定义远程命令里用到的命令和 sudo。

## 从 v0.4 升级

直接用新版本打开原数据目录即可，没有数据迁移。浏览器版的用法与 v0.4 相同；桌面版默认也使用 `~/.xxdeploy`，打开就能看到原来的服务器、代码仓库、流程和执行历史。两种形态可以换着用，但不能同时运行。

## 从 v0.3 升级

直接用新版本打开原数据目录即可，没有数据迁移。自动执行只在 xxdeploy 运行期间有效：自动执行过程中退出 xxdeploy，正在执行的步骤按“被中断”处理，重新启动后可以重试或再次点「自动执行」。

## 从 v0.2 升级

直接用新版本打开原数据目录即可。已有流程不做改动，照常执行：旧的「SVN 更新」步骤继续可用（只是不再出现在添加步骤的菜单中），它们引用的 `{{SvnWorkDir}}`、`{{PublishDir}}` 等仍是流程变量。想改用自动管理的目录，从新模板创建流程，或把旧流程的「SVN 更新」换成「拉取代码」，再把后续步骤的参数改为选择 `WorkProject`、`PublishDir` 等变量。

## 从 v0.1 升级

直接用新版本打开原数据目录即可，启动时自动迁移：

- 流程里填写的目标主机转成「服务器」，原来引用的 SSH 私钥凭据转为该服务器的私钥文件登录；
- 旧步骤转成“自定义命令”（本地命令 / 远程命令 / 上传文件），行为不变，可以逐个换成预置操作；
- 旧执行记录照常可查看。

需要注意：

- 覆盖命令改成了 `rsync -a --checksum --itemize-changes`，目标机的 sudoers 要同步修改（见上文）；
- 不再调用系统 ssh，`~/.ssh/config` 中的主机别名和 `ProxyJump` 不再生效，请在服务器中填写可直连的地址；
- `~/.ssh/known_hosts` 中已有的主机记录仍会用于校验，没有记录的服务器到服务器页测试连接并信任。

## 开发

```bash
go run . -dev -no-browser          # 后端 127.0.0.1:5080
cd web && npm run dev              # 前端 http://127.0.0.1:5173（/api 代理到后端）
```

开发模式下先访问后端打印的登录链接，或在前端登录页粘贴令牌。

页面在两种形态中是同一份代码。只有桌面版才有的功能（保存对话框、打开目录、在浏览器中打开）走 `/api/desktop/*` 接口，页面根据 `/api/auth/check` 返回的 `desktop` 决定是否显示。浏览器里开发完，用 `wails3 task run` 在桌面窗口中检查一遍。

目录结构：

```text
main.go               入口：命令行参数、GIT_ASKPASS
main_web.go           浏览器版：启动服务、打开浏览器（默认构建）
main_desktop.go       桌面版：Wails 窗口、保存对话框、退出确认、运行日志（构建标签 desktop）
desktop_menu.go       桌面版的 macOS 中文菜单
internal/app          启动服务：数据目录锁、数据库、监听回环地址（两种形态共用）
internal/shellenv     macOS 桌面版读取登录 shell 的环境变量
internal/model        实体与状态
internal/store        SQLite（纯 Go 驱动，无需 CGO）与表结构迁移
internal/secret       服务器密码等敏感信息加密
internal/sshx         内置 SSH 客户端（密码 / 私钥 / agent，主机密钥校验，上传，HTTP 隧道）
internal/actions      预置操作：参数、命令预览、执行与结果判断；拉取代码与仓库缓存；步骤产生的变量
internal/engine       逐步执行、自动执行（倒计时）、日志落盘、SSE 事件分发
internal/check        校验、试运行、预检、服务器连接测试
internal/render       变量解析、shell 转义、脱敏
internal/proc         本地进程树终止（Unix 进程组 / Windows taskkill）
internal/templates    预置流程模板
internal/api          HTTP 接口、鉴权、旧数据迁移、静态资源、桌面版接口
web/                  Vue 3 + TypeScript + Element Plus
build/                桌面版构建配置：图标、Info.plist、Windows 清单与版本信息、NSIS 安装程序、Taskfile
Taskfile.yml          wails3 task 的入口
scripts/setversion/   把版本号写入桌面版的构建配置
scripts/e2e/          Docker 端到端测试（模拟目标机）
scripts/real-env/     本机 Docker 真实环境演练
.github/workflows/    发布工作流
```

## 发布新版本

`.github/workflows/release.yml`：在 master 上打 `v` 开头的标签并推送后，GitHub Actions 依次测试（`go vet`、`go test -race`、前端类型检查），构建桌面版（macOS 通用版、Windows 安装程序和免安装版）和 5 个平台的浏览器版，然后创建 GitHub Release，上传全部文件和 `SHA256SUMS.txt`（文件列表见「下载」）。

```bash
git checkout master && git pull
git tag v0.5.0
git push origin v0.5.0
```

- 标签格式为 `v主版本.次版本.修订号`；带后缀（如 `v0.6.0-beta.1`）时发布为预发布版本。标签指向的提交必须已经在 master 上，否则不发布。
- 只推送 master、不打标签时不构建。私有仓库中 macOS 构建机按 10 倍分钟数计费，没必要每次推送都打包。
- 在 Actions 页面选择「发布 → Run workflow」可以手动构建，产物在运行记录里下载（保留 7 天），不创建 Release。
- 同一个标签重新运行时，只替换 Release 里的文件。
- 用仓库自带的 `GITHUB_TOKEN` 创建 Release，不需要配置任何密钥。

## 真实环境演练

`scripts/real-env/` 在本机 Docker 中启动三个容器，再通过 HTTP 接口添加服务器和代码仓库、从模板创建流程（只选择服务器和仓库），完成两次发布（r1 首次部署逐步执行，r2 升级用自动执行），最后直接登录目标机核对结果：

| 容器 | 作用 |
|---|---|
| `xxreal-svn` | SVN 服务器（svnserve，账号密码认证） |
| `xxreal-tools` | 运维工具机：本机没有 svn / dotnet 时，`/tmp/xxdeploy-real/bin/` 下的转发脚本在这里执行真实的 `svn`、`dotnet publish` |
| `xxreal-target` | 客户服务器：Ubuntu 24.04 + systemd + sshd + ASP.NET Core 运行时；deploy 用户用随机密码登录（演示密码登录），只有最小 sudo 授权。运行 systemd 需要 `--privileged` |

```bash
bash scripts/real-env/up.sh            # 构建镜像、启动容器，并在本机启动 xxdeploy（127.0.0.1:5088）
bash scripts/real-env/run.sh           # 通过接口添加服务器、创建流程、逐步执行发布并核对
bash scripts/real-env/commit.sh 2.1.0  # 模拟开发者提交新版本，再到页面上发布
bash scripts/real-env/down.sh --purge  # 停止并清理
```

登录链接、deploy 密码、SVN 密码等保存在 `/tmp/xxdeploy-real/env`（权限 0600）。发布后可在 http://127.0.0.1:15000 打开目标服务器上的应用（经 SSH 隧道转发）。镜像默认使用华为云 apt 源，可用 `docker build --build-arg APT_MIRROR=http://mirrors.aliyun.com ...` 替换。

需要同时运行第二套环境时，设置容器名前缀、目录和端口，例如：

```bash
XXREAL_PREFIX=xxreal2 XXREAL_DIR=/tmp/xxdeploy-real2 XXREAL_SSH_PORT=2234 XXREAL_API_PORT=5098 XXREAL_APP_PORT=15010 bash scripts/real-env/up.sh
XXREAL_DIR=/tmp/xxdeploy-real2 bash scripts/real-env/run.sh
XXREAL_DIR=/tmp/xxdeploy-real2 bash scripts/real-env/down.sh --purge
```

## 端到端测试

`scripts/e2e/run.sh` 构建一个只有 sshd、sudo、tar、rsync 的 Alpine 容器作为目标机（容器内没有 systemd，`systemctl`/`journalctl` 用脚本模拟），在本机建一个 Git 仓库作为代码来源，然后通过 HTTP 接口用 Git 模板完整执行：添加代码仓库并测试连接、添加服务器并核对指纹（未知、信任、不一致）、按顺序执行（跳步被拒绝）、拉取代码到本次执行的目录、第二次发布只获取新提交且两次执行的目录互不影响、打包与上传校验、保留文件、拒绝确认时不执行、启动后崩溃被识别并自动显示日志、修复后重试、停止正在执行的远程命令、历史与日志下载、脱敏。测试使用临时 HOME 和临时密钥，不读写 `~/.ssh`。需要本机安装 git。

## 已知限制

- 不支持 `~/.ssh/config` 别名和 `ProxyJump` 跳板，不自动拨 VPN。
- 只管理 Linux + systemd 目标机；不做自动回滚（备份步骤会给出回滚命令，可人工回滚）。
- 目标机没有 `timeout` 命令时，远程命令没有超时保护（预检会提示）。
- 敏感变量的密文凭据仍通过环境变量提供，暂未接入系统钥匙串。
- 每次执行复制一份完整代码并在其中编译，代码很大时注意工作目录所在磁盘的空间（可调小保留次数或换磁盘）。
- Git 的 SSH 私钥不支持口令（请先 `ssh-add`，再选择「本机凭据」）；svn 1.10 以下只能通过命令行参数传递密码。
- 桌面版没有代码签名（macOS 只做了临时签名，没有经过 Apple 公证），第一次打开需要手动放行（见「下载」）；没有自动更新，新版本到 Releases 页面下载。
- 桌面版只提供 Windows（x64）和 macOS；Linux 请用浏览器版。
- 保存对话框打开时 macOS 不允许退出应用，先关闭对话框再退出。用 `kill` 结束时最多等 10 秒，之后直接结束进程。
- 自动输入 sudo 密码依赖 sudo 的凭据缓存：服务器设置了 `timestamp_timeout=0`（每次都要输入密码）时不能用，预检会提示。sudo-rs 0.2（Ubuntu 24.04 的可选包）在密码错误时会连续尝试 3 次，开启了登录失败锁定的服务器上请先用「测试连接」确认密码。
- 勾选了「独立 SSH 会话」的远程步骤每步单独登录一次（大约多 0.2 秒，服务器的登录记录里每步都是一次登录），也不继承其他步骤的 `cd`、`export`。其余远程步骤共用本次发布的一个连接（见「共享 SSH 会话」）。
