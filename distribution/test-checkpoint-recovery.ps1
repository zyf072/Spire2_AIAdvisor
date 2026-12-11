# PowerShell 7.5+. Isolated synthetic checkpoints, no game files required.
$ErrorActionPreference = 'Stop'
$source = Get-Content (Join-Path $PSScriptRoot '../src/Saves/PendingCheckpoint.cs') -Raw
$imports = 'using System; using System.IO; using System.Collections.Generic; using System.Linq;'
Add-Type -TypeDefinition ($imports + $source + @'
public static class RecoveryTests
{
    static byte[] Data(int n) => JsonSerializer.SerializeToUtf8Bytes(new {
        start_time=123, current_act_index=0, visited_map_coords=new[]{new {col=1,row=n}}
    });
    static int count;
    static void Check(bool ok,string name) {
        if (!ok) throw new Exception(name);
        count++;
    }
    public static int Run(string root)
    {
        var primary=Path.Combine(root,"cache");
        var other=Path.Combine(root,"fallback");
        var path=Path.Combine(root,"current_run.save");
        var mp=Path.Combine(root,"current_run_mp.save");
        PendingCheckpoint Open(string p) => new(p,[primary,other],_=>{});
        string Pending() => Directory.GetFiles(primary,"*.pending",SearchOption.AllDirectories).Single();
        bool Is(int n) => File.ReadAllBytes(path).SequenceEqual(Data(n));
        var first=Open(path);
        first.Begin(Data(1));
        Check(Open(mp).Recover().State==PendingCheckpoint.Outcome.None,"solo/mp separation");
        Check(Open(Path.Combine(root,"profile2","current_run.save")).Recover().Bytes==null,"profile separation");
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Restored && Is(1),"interrupted first save");
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None,"consumed once");
        var two=first.Begin(Data(2))!;
        Check(first.Recover(readingDuringWrite:true).Bytes!.SequenceEqual(Data(2)) && Is(1),"read during write");
        first.Begin(Data(3));
        Check(first.Recover(two.Id).State==PendingCheckpoint.Outcome.None && Is(1),"superseded callback");
        using(var held=new FileStream(path,FileMode.Open,FileAccess.Read,FileShare.Read)) {
            var result=Open(path).Recover();
            if(OperatingSystem.IsWindows())
                Check(result.State==PendingCheckpoint.Outcome.Protected && result.Bytes!.SequenceEqual(Data(3)) && Is(1),"protected native read");
        }
        Open(path).Recover();
        Check(Is(3) && File.ReadAllBytes(path+".advisor-previous").SequenceEqual(Data(1)),"replay and original preserved");
        first.Begin(Data(4));
        File.WriteAllBytes(path,Data(5));
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && Is(5),"external write wins");
        first.Begin(Data(6));
        File.Delete(path);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && !File.Exists(path),"external deletion wins");
        first.Begin(Data(7));
        first.Cancel();
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None && !File.Exists(path),"abandon before first write");
        first.Begin(Data(8));
        var f=Pending();
        var bad=File.ReadAllBytes(f);bad[^2]^=1;File.WriteAllBytes(f,bad);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && !File.Exists(path),"corruption rejected");
        first.Begin(Data(9));
        File.WriteAllBytes(path,Data(9));
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Restored && Is(9),"crash after successful rename");
        first.Begin(Data(10));
        File.SetLastWriteTimeUtc(path,DateTime.UtcNow.AddMinutes(-20));
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && Is(9),"intentional same-content rollback");
        var blocked=Path.Combine(root,"not-a-directory");
        File.WriteAllText(blocked,"x");
        var secondary=new PendingCheckpoint(mp,[blocked,other],_=>{});
        secondary.Begin(Data(11));
        Check(Open(mp).Recover().State==PendingCheckpoint.Outcome.Restored && File.ReadAllBytes(mp).SequenceEqual(Data(11)),"secondary cache and multiplayer replay");
        var ram=new PendingCheckpoint(path,[blocked],_=>{});
        ram.Begin(Data(12));
        Check(ram.Recover(readingDuringWrite:true).Bytes==null,"RAM never presented as durable");
        Check(ram.Recover().State==PendingCheckpoint.Outcome.Restored && Is(12),"in-process retry without writable cache");
        first.Begin(Data(13));
        first.Cancel();
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None && Is(12),"delete invalidates pending");
        File.Delete(path);
        var completed=Open(path);
        completed.Begin(Data(13));
        string history=Path.Combine(root,"history","123.run");
        Directory.CreateDirectory(Path.GetDirectoryName(history)!);
        File.WriteAllText(history,"{\"start_time\":123,\"win\":true}");
        Check(completed.Recover(readingDuringWrite:true).Bytes==null,"completed run hidden from pending read");
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && !File.Exists(path),"completed run never recreated after restart");
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None,"completed submission archived once");
        File.Delete(history);
        File.WriteAllBytes(path,Data(12));
        Check(first.Begin(Encoding.UTF8.GetBytes("{}"))==null,"malformed submission not staged");
        // Full-run protection is independent of the ordinary write journal.
        byte[] Solo(int n,long start=123) => JsonSerializer.SerializeToUtf8Bytes(new {
            start_time=start,current_act_index=0,players=new[]{new { gold=n }},
            visited_map_coords=new[]{new {col=1,row=n}}
        });
        string Mirror() => Directory.GetFiles(other,"*.checkpoint",SearchOption.AllDirectories).Single();
        void Put(byte[] bytes) => File.WriteAllBytes(path,bytes);
        bool Same(byte[] bytes) => File.ReadAllBytes(path).SequenceEqual(bytes);
        void Saved(int n) {
            var j=Open(path);var bytes=Solo(n);var t=j.Begin(bytes,123);Put(bytes);
            if(!j.Confirm(bytes,t))throw new Exception("seed failed");
        }
        var a=Solo(1);var b=Solo(2);Put(a);
        Check(!Open(path).SeedPilot(999,0,[(1,1)]),"reject wrong run at toggle");
        Check(!Open(path).SeedPilot(123,1,[(1,1)]),"reject wrong act");
        Check(!Open(path).SeedPilot(123,0,[(2,1)]),"reject wrong route");
        Check(Open(path).SeedPilot(123,0,[(1,1)]) && Same(a),"seed without mutating primary");
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None && File.Exists(Mirror()),"healthy continue keeps mirror");
        Put(a[..^5]);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Restored && Same(a),"restart after proven truncation");
        Check(File.ReadAllBytes(path+".advisor-previous").SequenceEqual(a[..^5]),"preserve damaged bytes");
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None,"no repeated restore");
        Open(path).Begin(b,123);
        File.Delete(Pending());
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Restored && Same(b),"lost journal recovered from in-flight F7 mirror");
        Open(path).Begin(a,123);
        File.WriteAllBytes(Pending(),File.ReadAllBytes(Pending())[..48]);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Restored && Same(a),"torn pending with matching checksum");
        Open(path).Begin(b,123);Put(b[..^3]);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Restored && Same(b),"truncation during native save");
        Saved(4);Put(Solo(4)[..^4]);
        using(var held=new FileStream(path,FileMode.Open,FileAccess.Read,FileShare.Read)){
            var r=Open(path).Recover();
            if(OperatingSystem.IsWindows())Check(r.State==PendingCheckpoint.Outcome.Protected && r.Bytes!.SequenceEqual(Solo(4)),"locked partial file can serve verified copy");
        }
        Open(path).Recover();Check(Same(Solo(4)),"retry after unlock");
        Saved(5);Put(a);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None && Same(a) && !Open(path).HasPilotCopy,"intentional SL wins");
        Saved(6);Put(Solo(8,999));
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None && Same(Solo(8,999)),"other run wins");
        Saved(7);string parked=Mirror()+".inactive";File.Delete(path);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None && !File.Exists(path) && !Open(path).HasPilotCopy,"delete never resurrects confirmed run");
        Check(File.Exists(parked) && Open(path).Recover().State==PendingCheckpoint.Outcome.None,"missing primary parks one inactive copy");
        Saved(8);Open(path).Cancel();Check(!Open(path).HasPilotCopy,"abandon clears mirror");
        Saved(9);Put([]);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && Same([]),"empty file has no identity");
        Saved(10);Put(Solo(10)[..8]);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && Same(Solo(10)[..8]),"short prefix lacks run id");
        Saved(11);Put(Solo(12)[..^3]);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && Same(Solo(12)[..^3]),"different damaged bytes preserved");
        Saved(12);var damaged=File.ReadAllBytes(Mirror());damaged[^2]^=1;File.WriteAllBytes(Mirror(),damaged);Put(Solo(12)[..^3]);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && Same(Solo(12)[..^3]),"damaged mirror rejected");
        Saved(13);var manual=Open(path);var manualTicket=manual.Begin(a);Put(a);manual.Confirm(a,manualTicket);
        Check(!Open(path).HasPilotCopy,"manual/F8 save retires stale mirror");
        var multi=Open(mp);var multiTicket=multi.Begin(a,123);File.WriteAllBytes(mp,a);multi.Confirm(a,multiTicket);
        Check(!multi.HasPilotCopy,"multiplayer never arms mirror");
        Saved(14);var same=Open(path);var otherTicket=same.Begin(Solo(15,456),123);
        Check(!same.HasPilotCopy,"new run cannot inherit F7");
        same.Cancel();
        Saved(16);
        Open(path).Begin(a,123);
        var oldPending=File.ReadAllBytes(Pending());
        Open(path).Begin(b,123);
        File.WriteAllBytes(Pending(),oldPending);
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.Conflict && Same(Solo(16)),"mixed generations never replay");
        Check(Open(path).Recover().State==PendingCheckpoint.Outcome.None,"conflicting records remain inactive after restart");
        Saved(17);
        Check(Open(path).Recover(retrying:true).State==PendingCheckpoint.Outcome.Restored,"verified retry clears temporary warning");
        for(int i=0;i<100;i++)Saved(i);
        Check(File.Exists(Mirror()) && Same(Solo(99)),"100 saves leave one rolling mirror");
        Check(!Open(Path.Combine(root,"profile2","current_run.save")).HasPilotCopy,"profile isolation");
        Open(path).Cancel();
        return count;
    }
}
'@) -CompilerOptions '/nullable:enable'
$tmp = [IO.Directory]::CreateTempSubdirectory('AdvisorRecoveryTest-')
try {
    $n = [AlphaDefectAdvisor.RecoveryTests]::Run($tmp.FullName)
    "PASS $n checkpoint recovery checks"
} finally {
    $root = [IO.Path]::GetFullPath([IO.Path]::GetTempPath()).TrimEnd('\','/')
    if ($tmp.Parent.FullName.TrimEnd('\','/') -eq $root -and $tmp.Name.StartsWith('AdvisorRecoveryTest-')) {
        Remove-Item -LiteralPath $tmp.FullName -Recurse -Force
    }
}
