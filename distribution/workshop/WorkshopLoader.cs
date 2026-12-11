using System.Reflection;
using System.Runtime.Loader;
using System.Text.Json;
using Godot;
using MegaCrit.Sts2.Core.Debug;
using MegaCrit.Sts2.Core.Modding;

namespace AlphaDefectWorkshop;

[ModInitializer(nameof(Initialize))]
public static class WorkshopLoader
{
    static string GameVersion()
    {
        var version = ReleaseInfoManager.Instance?.ReleaseInfo?.Version;
        if (string.IsNullOrWhiteSpace(version)) {
            var bin = Path.GetDirectoryName(OS.GetExecutablePath())!;
            foreach (var dir in new[] { bin, Path.Combine(bin,"..","Resources"), Path.Combine(bin,"..","..","..") }) {
                var file = Path.Combine(dir,"release_info.json");
                if (!File.Exists(file)) continue;
                using var info = JsonDocument.Parse(File.ReadAllBytes(file));
                if (info.RootElement.TryGetProperty("version",out var value)) version=value.GetString();
                if (!string.IsNullOrWhiteSpace(version)) break;
            }
        }
        return version?.Trim().TrimStart('v','V') ?? "";
    }

    public static void Initialize()
    {
        var loader = typeof(WorkshopLoader).Assembly;
        var directory = Path.GetDirectoryName(loader.Location)!;
        string version = "", stage = "读取游戏版本";
        try {
            version = GameVersion();
            string adapter = version;
            static string FileName(string v) => $"AlphaDefectAdvisor-{v}." + (v == "0.111.1" ? "bin" : "dll");
            if (version.Length == 0) {
                var candidates = new[]{"0.111.1","0.115.0"}.Where(v=>File.Exists(Path.Combine(directory,FileName(v)))).ToArray();
                if (candidates.Length != 1) throw new InvalidDataException("无法确定游戏分支，请检查 release_info.json。");
                adapter = candidates[0];
            }
            var path = Path.Combine(directory, FileName(adapter));
            stage = "加载游戏适配器";
            if (!File.Exists(path)) throw new FileNotFoundException($"缺少 {Path.GetFileName(path)}。请运行对应游戏分支的安装器，并检查是否同时启用了工坊副本。",path);
            var context = AssemblyLoadContext.GetLoadContext(loader)!;
            var assembly = adapter == "0.111.1" ? context.LoadFromAssemblyPath(path)
                : context.Assemblies.SingleOrDefault(a => a.GetName().Name == "AlphaDefectAdvisor")
                  ?? throw new FileLoadException("游戏未加载清单 extra_dlls 中的测试版适配器。", path);
            if (!string.Equals(Path.GetFullPath(assembly.Location),Path.GetFullPath(path),
                    OperatingSystem.IsWindows()?StringComparison.OrdinalIgnoreCase:StringComparison.Ordinal))
                throw new InvalidOperationException($"已加载另一份 Advisor，请只启用一份。另一份位于 {assembly.Location}");
            GD.Print($"[AlphaDefectAdvisor] Game {version}, loading adapter {adapter} from {directory}");
            stage = "注册模组功能";
            var advisor = assembly.GetType("AlphaDefectAdvisor.Advisor",throwOnError:true)!;
            advisor.GetMethod("InitializeWorkshop", Type.EmptyTypes)!.CreateDelegate<Action>()();
        } catch(Exception ex) {
            var cause=ex.GetBaseException();
            string? hint=cause switch {
                FileNotFoundException f when f.FileName != null && Path.GetFileName(f.FileName).StartsWith("AlphaDefectAdvisor-")
                    => "退出游戏，运行对应游戏分支的安装器，选择安装或更新。",
                InvalidOperationException when cause.Message.StartsWith("已加载另一份 Advisor")
                    => "退出游戏，检查本地和工坊副本，只启用一份。",
                InvalidDataException or JsonException when stage=="读取游戏版本"
                    => "在 Steam 中核对游戏分支并验证游戏文件，再用匹配的安装包更新。",
                FileNotFoundException or FileLoadException or TypeLoadException when cause.Message.Contains("BaseLib",StringComparison.OrdinalIgnoreCase)
                    => "请检查实际加载的 BaseLib 版本（至少 3.4.9）和兼容组件，避免同时加载多份。",
                _ => null
            };
            string status=hint==null ? "需要反馈" : "需要操作";
            string message=$"[{status}] AI决策学习在{stage}时失败。\n游戏 {version}\n{directory}\n{cause.GetType().Name}: {cause.Message}\n"+
                (hint ?? "请将完整错误和操作步骤反馈给作者。发送前可遮住个人路径。");
            GD.PushError(message+"\n"+ex);
            try {
                string file=Path.Combine(OS.GetUserDataDir(),"SpireCoach","startup-error.txt");
                Directory.CreateDirectory(Path.GetDirectoryName(file)!);
                File.WriteAllText(file,message+"\n"+ex);
                message+="\n详细记录："+file;
            } catch(Exception logError) {
                GD.PushWarning(logError.ToString());
                message+="\n无法写入独立报告，请查看游戏日志 logs/godot.log。";
                hint=null;
            }
            if(hint==null) message+="\n"+ex;
            if(DisplayServer.GetName()!="headless") OS.Alert(message,"AI决策学习");
            throw;
        }
    }
}
