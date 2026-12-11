using System.Diagnostics;
using System.Text;

namespace AlphaDefectAdvisor;

// Independent of Godot and of the model process. Even a failed Python extraction gets a report.
internal static class LocalChecks
{
    static readonly object Gate=new();
    static readonly Dictionary<WorkerModel,(long time,Task<string> report)> Recent=new();
    internal static bool Running(WorkerModel key)
    {
        lock(Gate) return Recent.TryGetValue(key,out var entry) && !entry.report.IsCompleted;
    }
    internal static Task<string> For(WorkerModel model)
    {
        lock(Gate) {
            long now=Environment.TickCount64;
            if(Recent.TryGetValue(model,out var prior) && now-prior.time<60000) return prior.report;
            var check=Task.Run(()=>Inspect(model));
            Recent[model]=(now,check);
            return check;
        }
    }

    internal static string Probe(string root)
    {
        Directory.CreateDirectory(root);
        string id=".advisor-test-"+Guid.NewGuid().ToString("N");
        string a=Path.Combine(root,id),b=a+".moved";
        try {
            Directory.CreateDirectory(a);
            File.WriteAllText(Path.Combine(a,"probe"),"ok");
            Directory.Move(a,b);
            if(File.ReadAllText(Path.Combine(b,"probe"))!="ok") throw new IOException("Readback mismatch");
            File.Delete(Path.Combine(b,"probe"));
            Directory.Delete(b);
            return "write/rename/read/delete OK, free MiB="+new DriveInfo(Path.GetPathRoot(Path.GetFullPath(root))!).AvailableFreeSpace/1048576;
        } finally {
            foreach(var dir in new[]{a,b}) try {
                File.Delete(Path.Combine(dir,"probe"));
                if(Directory.Exists(dir)) Directory.Delete(dir);
            } catch { }
        }
    }

    // Evaluate first so a throwing probe cannot leave a misleading OK line.
    static string Result(string name, Func<string> action)
    {
        try { return name + " OK " + action(); }
        catch(Exception ex) { return name + " FAILED " + ex.GetType().Name + " " + ex.Message; }
    }

    static async Task<string> Inspect(WorkerModel model)
    {
        var report=new StringBuilder("\n[Local checks]");
        void Test(string name,Func<string> action) => report.AppendLine().Append(Result(name,action));
        Test("profile-cache",()=>Probe(RuntimeFiles.Cache));
        Test("local-cache",()=>Probe(RuntimeFiles.Local));
        string mod=RuntimeFiles.Mod;
        Test("worker.py",()=>{using var f=File.OpenRead(Path.Combine(mod,"worker.py"));return f.Length.ToString();});
        Test("runtime-pack",()=>{
            string path=Path.Combine(mod,OperatingSystem.IsMacOS()?"runtime-osx-arm64":"runtime");
            string hash=File.ReadAllText(path+".sha256").Trim();
            Verify(path+".pack",hash);
            return Directory.Exists(Path.Combine(RuntimeFiles.Cache,hash+".partial"))?"legacy .partial present (ignored)":"SHA256";
        });
        if(model.Family=="spirenet") Test("checkpoint",()=>WeightRecovery.Inspect(mod,model.Character));
        if(OperatingSystem.IsWindows()) Test("VC-x64",()=>{
            string? version=Microsoft.Win32.Registry.GetValue(@"HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft\VisualStudio\14.0\VC\Runtimes\x64","Version",null) as string;
            if(!Version.TryParse(version?.TrimStart('v','V'),out var installed) || installed<new Version(14,52,37025))
                throw new InvalidOperationException($"expected >= 14.52.37025, installed {version ?? "unknown"}");
            return installed.ToString();
        });
        try {
            if(RuntimeFiles.Active is {} dir) {
                report.AppendLine().Append(dir.StartsWith(RuntimeFiles.Cache,StringComparison.OrdinalIgnoreCase)?"runtime=profile":"runtime=local");
                var info=new ProcessStartInfo(RuntimeFiles.PythonExecutable(dir)) {
                    UseShellExecute=false,CreateNoWindow=true,RedirectStandardOutput=true,RedirectStandardError=true,
                    WorkingDirectory=dir
                };
                info.ArgumentList.Add("-IB");
                info.ArgumentList.Add("-c");
                info.ArgumentList.Add("import sys,numpy,torch;print(sys.version.split()[0],numpy.__version__,torch.__version__,torch.ones(1).item())");
                using var child=Process.Start(info)!;
                var stdout=child.StandardOutput.ReadToEndAsync();
                var stderr=child.StandardError.ReadToEndAsync();
                try { await child.WaitForExitAsync().WaitAsync(TimeSpan.FromSeconds(12)); }
                catch { if(!child.HasExited)child.Kill(true);throw; }
                report.AppendLine().Append("python/numpy/torch ").Append(child.ExitCode==0?"OK":"FAILED "+child.ExitCode)
                    .Append(' ').Append(await stdout).Append(await stderr);
            } else report.AppendLine().Append("Python skipped: runtime not ready");
        } catch(Exception ex) { report.AppendLine().Append("Python probe FAILED ").Append(ex.Message); }
        return report.ToString();
    }

    static void Verify(string path,string expected)
    {
        using var stream=File.OpenRead(path);
        RuntimeArchive.Verify(stream,expected);
    }
}
