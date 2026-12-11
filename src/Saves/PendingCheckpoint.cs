using System.Security.Cryptography;
using System.Text;
using System.Text.Json;

namespace AlphaDefectAdvisor;

// Shared by pending writes, emergency snapshots and the rolling reward checkpoint.
// A loose reward or emergency snapshot never authorizes replacement of a live save.
internal static class CheckpointFiles
{
    internal static string SlotKey(string path)
    {
        string full=Path.GetFullPath(path);
        string key=OperatingSystem.IsWindows() ? full.ToUpperInvariant() : full;
        return Convert.ToHexString(SHA256.HashData(Encoding.UTF8.GetBytes(key)));
    }

    internal static void WriteNew(string path,byte[] bytes)
    {
        using var file=new FileStream(path,FileMode.CreateNew,FileAccess.Write,FileShare.None);
        file.Write(bytes);
        file.Flush(true);
    }
}

// One outstanding game submission per absolute save path. Only a ticket written
// for this exact destination can authorize a replay. Never rank loose .save files.
internal sealed class PendingCheckpoint
{
    internal sealed record Ticket(string Id, string Target, string Before, byte[] Bytes);
    internal enum Outcome { None, Restored, Protected, Waiting, Conflict }
    internal sealed record Result(Outcome State, byte[]? Bytes = null, string? Reason = null);
    readonly string target;
    readonly string[] files;
    readonly Action<string> log;
    readonly string? pilotFile;
    const string Verified = "verified-full-run";
    internal bool HasPilotCopy => pilotFile!=null && File.Exists(pilotFile);
    internal long PilotWriteTime { get; private set; }
    internal long? PilotLength { get; private set; }
    string? lastVerified;
    Ticket? memoryOnly;
    bool blocked;
    internal PendingCheckpoint(string path, IEnumerable<string> roots, Action<string> logger)
    {
        target = Path.GetFullPath(path);
        log = logger;
        string key = CheckpointFiles.SlotKey(target);
        var dirs = roots.Where(Path.IsPathFullyQualified).Distinct().ToArray();
        files = dirs.Select(r => Path.Combine(r,"recovery","pending",key+".pending")).ToArray();
        // Keep one independent copy outside Steam Cloud, preferably on the local cache path.
        if (Path.GetFileName(target)=="current_run.save" && dirs.Length!=0)
            pilotFile=Path.Combine(dirs[^1],"recovery","full-run",key+".checkpoint");
    }

    static string Digest(byte[] bytes) => Convert.ToHexString(SHA256.HashData(bytes));
    internal void RememberReadablePrimary()
    {
        // The first write after loading can encounter an exclusive lock. Keep
        // the last observable identity, but require an exact match after unlock.
        string stamp=Stamp(target);
        lastVerified=stamp=="missing" ? null : stamp;
    }
    static string Stamp(string path)
    {
        try {
            using var f = new FileStream(path,FileMode.Open,FileAccess.Read,FileShare.Read | FileShare.Delete);
            long time = File.GetLastWriteTimeUtc(f.SafeFileHandle).Ticks;
            return Convert.ToHexString(SHA256.HashData(f)) + "/" + time;
        } catch (FileNotFoundException) { return "missing"; }
          catch (DirectoryNotFoundException) { return "missing"; }
    }

    internal static void Validate(byte[] bytes)
    {
        using var doc = JsonDocument.Parse(bytes);
        var root = doc.RootElement;
        _ = root.GetProperty("start_time").GetInt64();
        _ = root.GetProperty("current_act_index").GetInt32();
        _ = root.GetProperty("visited_map_coords").GetArrayLength();
    }

    static void Publish(string path, byte[] bytes)
    {
        Directory.CreateDirectory(Path.GetDirectoryName(path)!);
        string temp = path+"."+Guid.NewGuid().ToString("N")+".tmp";
        try { CheckpointFiles.WriteNew(temp,bytes); File.Move(temp,path,true); }
        finally { try { File.Delete(temp); } catch(IOException) {} }
    }

    Ticket Read(string file)
    {
        byte[] data = File.ReadAllBytes(file);
        // A surviving checksum can authenticate the independent copy even when
        // the pending payload was torn. Never infer a match from slot or floor.
        if(file!=pilotFile && data.Length>=32 && HasPilotCopy &&
            !CryptographicOperations.FixedTimeEquals(data.AsSpan(0,32),SHA256.HashData(data.AsSpan(32)))) {
            byte[] backup=File.ReadAllBytes(pilotFile!);
            if(backup.Length>32 && CryptographicOperations.FixedTimeEquals(
                    data.AsSpan(0,32),SHA256.HashData(backup.AsSpan(32)))) data=backup;
        }
        if (data.Length <= 32 || !CryptographicOperations.FixedTimeEquals(
                data.AsSpan(0,32),SHA256.HashData(data.AsSpan(32))))
            throw new InvalidDataException("Pending checkpoint checksum mismatch");
        var ticket = JsonSerializer.Deserialize<Ticket>(data.AsSpan(32));
        if (ticket == null || !string.Equals(target,ticket.Target,OperatingSystem.IsWindows()
                ? StringComparison.OrdinalIgnoreCase : StringComparison.Ordinal))
            throw new InvalidDataException("Pending checkpoint destination mismatch");
        Validate(ticket.Bytes);
        return ticket;
    }

    // Moving a rejected record out of the active namespace prevents a later
    // rollback to the old digest from accidentally making it eligible again.
    bool Retire(string file, bool keep)
    {
        try {
            if (keep) File.Move(file,file+"."+Guid.NewGuid().ToString("N")+".inactive");
            else File.Delete(file);
            return true;
        } catch (FileNotFoundException) { return true; }
          catch (DirectoryNotFoundException) { return true; }
          catch (Exception ex) {
            log("Cannot retire pending checkpoint: "+ex.Message);
            return false;
        }
    }

    static byte[] Encode(Ticket ticket)
    {
        byte[] body = JsonSerializer.SerializeToUtf8Bytes(ticket);
        byte[] data = new byte[32+body.Length];
        SHA256.HashData(body).CopyTo(data,0);
        body.CopyTo(data,32);
        return data;
    }

    static bool Solo(JsonElement run,long start) => start>0 &&
        run.GetProperty("start_time").GetInt64()==start && run.GetProperty("players").GetArrayLength()==1;

    void ForgetPilot()
    {
        PilotLength=null;
        if (HasPilotCopy && !Retire(pilotFile!,false)) log("Cannot invalidate full-run copy");
    }

    // A disappeared save may be an intentional deletion. Keep at most one
    // inactive full-run record per slot, outside all automatic lookup paths.
    void ParkPilot()
    {
        PilotLength=null;
        if(!HasPilotCopy) return;
        try { File.Move(pilotFile!,pilotFile+".inactive",true); }
        catch(Exception ex) { blocked=true; log("Cannot isolate full-run copy: "+ex.Message); }
    }

    void Mirror(Ticket t,byte[]? encoded=null)
    {
        if(pilotFile==null) return;
        try {
            byte[] data=encoded ?? Encode(t);
            Publish(pilotFile,data);
            if(!File.ReadAllBytes(pilotFile).AsSpan().SequenceEqual(data))
                throw new IOException("Full-run copy failed readback");
            PilotWriteTime=File.GetLastWriteTimeUtc(target).Ticks;
            PilotLength=t.Bytes.LongLength;
        } catch(Exception ex) {
            ForgetPilot();
            log("Full-run copy unavailable: "+ex.Message);
        }
    }

    // F7 can be enabled between saves. Seed only from this exact native checkpoint.
    internal bool SeedPilot(long start,int act,(int col,int row)[] route)
    {
        if(pilotFile==null || blocked || memoryOnly!=null || files.Any(File.Exists)) return false;
        using var held=new FileStream(target,FileMode.Open,FileAccess.Read,FileShare.Read);
        using var buffer=new MemoryStream();
        held.CopyTo(buffer);
        byte[] bytes=buffer.ToArray();
        using var doc=JsonDocument.Parse(bytes);
        var run=doc.RootElement;
        if(!Solo(run,start) || run.GetProperty("current_act_index").GetInt32()!=act ||
            !run.GetProperty("visited_map_coords").EnumerateArray().Select(p=>
                (p.GetProperty("col").GetInt32(),p.GetProperty("row").GetInt32())).SequenceEqual(route)) return false;
        lastVerified=Stamp(target);
        Mirror(new(Guid.NewGuid().ToString("N"),target,Verified,bytes));
        return PilotLength!=null;
    }

    // A valid, different save can be an intentional SL. Only repair a provably
    // incomplete prefix of our exact submission with identifying run data intact.
    bool Truncated(Ticket t,string stamp)
    {
        if(stamp=="missing" || !File.Exists(target)) return false;
        using var stream=new FileStream(target,FileMode.Open,FileAccess.Read,FileShare.Read);
        if(stream.Length==0 || stream.Length>=t.Bytes.Length) return false;
        byte[] part=new byte[(int)stream.Length];
        stream.ReadExactly(part);
        if(!t.Bytes.AsSpan().StartsWith(part) || Stamp(target)!=stamp) return false;
        try { using var valid=JsonDocument.Parse(part); return false; }
        catch(JsonException) { }
        using var doc=JsonDocument.Parse(t.Bytes);
        long start=doc.RootElement.GetProperty("start_time").GetInt64();
        if(!Solo(doc.RootElement,start)) return false;
        var reader=new Utf8JsonReader(part,false,default);
        while(reader.Read()) {
            if(reader.TokenType!=JsonTokenType.PropertyName) continue;
            if(reader.CurrentDepth==1 && reader.ValueTextEquals("start_time") && reader.Read() &&
                reader.TryGetInt64(out long id) && id==start) return true;
        }
        return false;
    }

    internal void Cancel()
    {
        ForgetPilot();
        lastVerified = null;
        memoryOnly = null;
        blocked = false;
        foreach (string file in files) if (File.Exists(file) && !Retire(file,true)) blocked=true;
    }

    internal Ticket? Begin(byte[] bytes,long fullRunStart=0)
    {
        memoryOnly = null;
        string before;
        try { before = Stamp(target); }
        catch (Exception) { before = lastVerified ?? "unknown"; }
        blocked = true;
        try { Validate(bytes); }
        catch (Exception ex) { Cancel(); log("Cannot stage checkpoint: "+ex.Message); return null; }
        var ticket = new Ticket(Guid.NewGuid().ToString("N"),target,before,bytes);
        byte[] data=Encode(ticket);
        bool mirror=false;
        if(fullRunStart>0 && pilotFile!=null) {
            try { using var doc=JsonDocument.Parse(bytes); mirror=Solo(doc.RootElement,fullRunStart); }
            catch(Exception ex) { log("Cannot identify full-run save: "+ex.Message); }
        }
        if(mirror) Mirror(ticket,data);
        else ForgetPilot();
        foreach (string file in files) {
            try {
                Publish(file,data);
                foreach (string other in files)
                    if (other!=file && File.Exists(other) && !Retire(other,true)) return null;
                blocked = false;
                return ticket;
            } catch (Exception ex) { log("Staging failed: "+ex.Message); }
        }
        foreach(string file in files) if(File.Exists(file) && !Retire(file,true)) return null;
        // Even if both cache volumes are unavailable, keep retrying the original
        // in this process. A RAM-only copy must never acknowledge a durable save.
        memoryOnly=ticket;
        blocked=false;
        return ticket;
    }

    internal bool Confirm(byte[] submitted, Ticket? ticket)
    {
        string stamp = Stamp(target);
        if (!stamp.StartsWith(Digest(submitted)+"/",StringComparison.Ordinal)) return false;
        lastVerified = stamp;
        memoryOnly = null;
        if (ticket!=null) foreach (string file in files)
            if (File.Exists(file) && Read(file).Id==ticket.Id) Retire(file,false);
        if(ticket!=null && HasPilotCopy) {
            try {
                var copy=Read(pilotFile!);
                if(copy.Id!=ticket.Id || !copy.Bytes.AsSpan().SequenceEqual(submitted)) ForgetPilot();
                else if(copy.Before!=Verified) Mirror(copy with { Before=Verified });
                else PilotWriteTime=File.GetLastWriteTimeUtc(target).Ticks;
            } catch(Exception ex) { ForgetPilot(); log("Full-run verification: "+ex.Message); }
        }
        return true;
    }

    internal Result Recover(string? expectedId = null, bool readingDuringWrite = false, bool retrying = false)
    {
        if (blocked) return new(Outcome.None);
        string[] present = files.Where(File.Exists).ToArray();
        bool fromPilot=present.Length==0 && memoryOnly==null;
        if(fromPilot && (!HasPilotCopy || readingDuringWrite)) return new(Outcome.None);
        if (present.Length>1 || (memoryOnly!=null && present.Length!=0))
            return new(Outcome.Conflict,null,"Multiple pending records");
        string? file = fromPilot ? pilotFile : present.FirstOrDefault();
        Ticket Current() => file==null ? memoryOnly! : Read(file);
        Ticket t;
        try { t=Current(); }
        catch (Exception ex) {
            if(readingDuringWrite) return new(Outcome.None);
            if (file!=null && ex is not IOException && ex is not UnauthorizedAccessException) {
                ParkPilot();
                if(!fromPilot) Retire(file,true);
                return new(Outcome.Conflict,null,ex.Message);
            }
            return new(Outcome.Waiting,null,ex.Message);
        }
        if (expectedId!=null && t.Id!=expectedId) return new(Outcome.None);
        Result Conflict(string reason) {
            blocked=true;
            lastVerified=null;
            ParkPilot();
            if(!fromPilot && file!=null) Retire(file,true);
            log("Automatic restore cancelled for "+target+" — "+reason);
            return new(Outcome.Conflict,null,reason);
        }
        string temp=target+".advisor-"+Guid.NewGuid().ToString("N")+".tmp";
        try {
            // Native completion writes saves/history/<start_time>.run before deleting
            // current_run.save. A leftover journal must never serve or replay that run.
            using var submitted=JsonDocument.Parse(t.Bytes);
            long start=submitted.RootElement.GetProperty("start_time").GetInt64();
            string history=Path.Combine(Path.GetDirectoryName(target)!,"history",
                start.ToString(System.Globalization.CultureInfo.InvariantCulture)+".run");
            if(File.Exists(history))
                return readingDuringWrite ? new(Outcome.None) : Conflict("Run history already exists for this checkpoint");
            if (readingDuringWrite) {
                if (file!=null && Stamp(target)==t.Before) return new(Outcome.Protected,t.Bytes);
                return new(Outcome.None);
            }
            // A crash between publishing the mirror and publishing its journal
            // can leave two generations. Neither may silently supersede the other.
            if(!fromPilot && HasPilotCopy) {
                Ticket? mirror=null;
                try { mirror=Read(pilotFile!); }
                catch(InvalidDataException) { ParkPilot(); }
                if(mirror!=null && mirror.Id!=t.Id) return Conflict("Different full-run and pending generations");
            }
            string actual=Stamp(target);
            if(fromPilot && actual.StartsWith(Digest(t.Bytes)+"/",StringComparison.Ordinal)) {
                if(t.Before!=Verified) Mirror(t with { Before=Verified });
                lastVerified=actual;
                PilotWriteTime=File.GetLastWriteTimeUtc(target).Ticks;
                PilotLength=t.Bytes.Length;
                return new(retrying ? Outcome.Restored : Outcome.None);
            }
            if(!fromPilot && actual.StartsWith(Digest(t.Bytes)+"/",StringComparison.Ordinal) && Confirm(t.Bytes,t)) return new(Outcome.Restored);
            string before=t.Before;
            if(fromPilot && actual=="missing") {
                ParkPilot(); // Never recreate a disappeared save from a rolling copy.
                return new(Outcome.None);
            }
            if(fromPilot && actual==before) {
                // Only replay a lost pending submission over an unchanged save
                // of the same run. A finished or abandoned run must stay gone.
                using var prior=JsonDocument.Parse(File.ReadAllBytes(target));
                using var next=JsonDocument.Parse(t.Bytes);
                if(!Solo(prior.RootElement,next.RootElement.GetProperty("start_time").GetInt64()))
                    return Conflict("Full-run copy belongs to a different run");
            }
            if(actual!=before || before=="unknown") {
                bool matching=fromPilot || HasPilotCopy && Read(pilotFile!).Id==t.Id;
                if(matching && Truncated(t,actual)) before=actual;
                else if(fromPilot && t.Before==Verified) {
                    // An intact manual load, cloud update or different run wins.
                    try { Validate(File.ReadAllBytes(target)); }
                    catch(Exception ex) when(ex is JsonException or KeyNotFoundException or InvalidOperationException or FormatException) {
                        return Conflict("Damaged save cannot be matched to the full-run copy");
                    }
                    ForgetPilot();
                    return new(Outcome.None);
                } else return Conflict("Original file changed or its prior identity is unknown");
            }
            // Use a separate temporary file. Never reuse the game's .tmp or
            // overwrite its .backup. Preserve the displaced original on disk.
            try {
                CheckpointFiles.WriteNew(temp,t.Bytes);
                if (Current().Id!=t.Id) return new(Outcome.None);
                if (Stamp(target)!=before) return Conflict("Destination changed before commit");
                if (before=="missing") File.Move(temp,target);
                else {
                    string displaced=target+".advisor-previous";
                    File.Replace(temp,target,displaced);
                    // A non-game writer could still race the last comparison.
                    // Preserve both versions and put its bytes back if ours are
                    // still current. Never overwrite a third writer's changes.
                    if (Stamp(displaced)!=before) {
                        if (Stamp(target).StartsWith(Digest(t.Bytes)+"/",StringComparison.Ordinal))
                            File.Replace(displaced,target,target+".advisor-conflict-"+t.Id);
                        return Conflict("External write during replacement. Check the preserved copies");
                    }
                }
            } catch (Exception ex) {
                // Only native run loading may use this verified snapshot while
                // the original remains unchanged but cannot yet be replaced.
                if (file!=null && Stamp(target)==before && Current().Id==t.Id)
                    return new(Outcome.Protected,t.Bytes,ex.Message);
                throw;
            }
            if (!Confirm(t.Bytes,t)) return Conflict("Restored file changed during verification");
            log("Recovered and verified original checkpoint "+Digest(t.Bytes)[..12]+" "+target);
            return new(Outcome.Restored);
        } catch(Exception ex) { return new(Outcome.Waiting,null,ex.Message); }
        finally { try { File.Delete(temp); } catch(Exception) {} }
    }
}
