# 开发指南

[返回文档目录](../README.md)

下列命令从仓库根目录执行。重现已发布版本时先检出对应标签。当前主分支整理过源码目录，旧标签保留原布局。

## 源码位置

| 目录 | 内容 |
| --- | --- |
| [src](../../src) | 测试版适配器。Advice 读取局面和建议，Automation 负责接管，UI 绘制局内提示，CardStats 查询抓牌数据，Review 记录复盘，Saves 保护存档，Runtime 管理模型进程与诊断。 |
| [Encoder](../../Encoder)、[SpireNetEncoding](../../SpireNetEncoding) | 局面编码与编译期工具 |
| [worker.py](../../worker.py)、[spirenet](../../spirenet) | 本地推理入口、模型代码和权重清单 |
| [distribution](../../distribution) | 安装器、打包、工坊、回归测试和[抓牌采样](../../distribution/sampling/README.md) |
| [distribution/sources](../../distribution/sources) | 各发布版本的正式版适配器源码快照 |

## 编译适配器

使用 .NET 9 SDK。将 GameDir 指向目标分支含 sts2.dll、GodotSharp.dll 和 0Harmony.dll 的目录，将 BaseLibPath 指向对应的 BaseLib.dll。

```sh
dotnet build AlphaDefectAdvisor.csproj -c Release -p:GameDir="/path/to/game/assemblies" -p:BaseLibPath="/path/to/BaseLib.dll"
```

主项目对应 v0.115.0。构建 v0.111.1 时，将[正式版源码快照](../../distribution/sources/stable-adapter-3.0.2-v0.111.1.zip)解压到独立目录，在其中使用正式版的游戏程序集编译，并在上述命令中加上 `-p:DefineConstants=STS2_STABLE`。两个分支共用事件描述数据。用正式版程序集构建 `distribution/workshop/WorkshopLoader.csproj`，将输出的 `WorkshopLoader.dll` 作为包内的 `AlphaDefectAdvisor.dll`。正式版加载同目录的 `AlphaDefectAdvisor-0.111.1.bin`。测试版清单在 `extra_dlls` 声明 `AlphaDefectAdvisor-0.115.0.dll`，由游戏加载，再由加载器初始化。编译只生成适配器，完整运行还需要模型、运行环境及其他随包资源。

## 还原 3.0.2 权重

使用 Python 3.11 或更高版本。任一测试版完整包均包含六角色权重。脚本逐个核对 SHA-256，遇到同名但内容不同的文件会停止。

```sh
gh release download v3.0.2 --repo zyf072/Spire2_AIAdvisor --pattern AIAdvisor-3.0.2-Beta-v0.115.0-Windows-x64.zip
python distribution/restore-weights.py AIAdvisor-3.0.2-Beta-v0.115.0-Windows-x64.zip
```

## 验证

在 PowerShell 中运行 `distribution/test-relic-counters.ps1 -GameDir <游戏程序集目录> -Adapter <编译出的 DLL>` 核验计数等待。切换游戏分支时使用新的 PowerShell 进程。更多测试见[3.0.2 版本说明](../3.0.2/README.md)。

[Mac 构建旧例](mac-2.8.2.md)保留 2.8.2 的安装器交叉编译和测试步骤。

## 维护下载表

新版本的说明放在 `docs/<版本号>/README.md`，同目录保存八个包的 `SHA256SUMS`。在主页末尾的版本表首行加入版本号、说明链接和一句摘要，并在[文档目录](../README.md)补上入口。

`distribution/build_installer.py` 默认构建完整包和更新包。只构建其中一类时使用 `--kind full` 或 `--kind update`。更新包文件名以 `-Update.zip` 结尾，安装目标清单与完整包一致。

GitHub 最新发布可用后，在仓库根目录执行 `python distribution/update-downloads.py --write`。脚本核对版本、分支、系统和八个附件的 SHA-256，更新主页和本地发布声明中的下载表。发布页正文需同步提交。省略 `--write` 可以只检查。
