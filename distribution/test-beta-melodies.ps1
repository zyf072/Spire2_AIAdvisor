# Use the v0.115.0 beta assemblies in a fresh PowerShell process.
param([Parameter(Mandatory)][string]$GameDir, [Parameter(Mandatory)][string]$Adapter)
$ErrorActionPreference = 'Stop'
foreach ($name in 'GodotSharp','0Harmony','sts2') {
    [void][Reflection.Assembly]::LoadFrom((Join-Path $GameDir "$name.dll"))
}
$mod = [Reflection.Assembly]::LoadFrom((Resolve-Path $Adapter).Path)
function Blank([Type]$type) { [Runtime.CompilerServices.RuntimeHelpers]::GetUninitializedObject($type) }
function Field($obj,[Type]$type,$name,$value) {
    $type.GetField($name,'NonPublic,Instance').SetValue($obj,$value)
}
$me = Blank ([MegaCrit.Sts2.Core.Entities.Players.Player])
$creature = Blank ([MegaCrit.Sts2.Core.Entities.Creatures.Creature])
$state = Blank ([MegaCrit.Sts2.Core.Combat.CombatState])
$creature.CombatState = $state
Field $me $me.GetType() '<Creature>k__BackingField' $creature
$fool = Blank ([MegaCrit.Sts2.Core.Models.Characters.Fool])
Field $me $me.GetType() '<Character>k__BackingField' $fool
Field $fool ([MegaCrit.Sts2.Core.Models.AbstractModel]) '<Id>k__BackingField' ([MegaCrit.Sts2.Core.Models.ModelId]::new('CHARACTER','FOOL'))
$history = [MegaCrit.Sts2.Core.Combat.CombatManager]::Instance.History
$entries = $history.GetType().GetField('_entries','NonPublic,Instance').GetValue($history)
$players = [MegaCrit.Sts2.Core.Entities.Players.Player[]]@()
$baton = Blank ([MegaCrit.Sts2.Core.Models.Relics.ConductorsBaton])
$paid = [Collections.Generic.HashSet[int]]::new()
Field $baton $baton.GetType() '_triggeredCompletions' $paid
[MegaCrit.Sts2.Core.Models.AbstractModel].GetProperty('IsMutable').SetValue($baton,$true)
$baton.Owner = $me
$obs = $mod.GetType('Sts2Headless.Observation')
$bits = $mod.GetType('SpireHost.Obs.Encoding.ObsEncoder').GetMethod('MelodyBits',[Reflection.BindingFlags]'NonPublic,Static')
function Play($tag) {
    $card = Blank ([MegaCrit.Sts2.Core.Models.Cards.WahBlast])
    [MegaCrit.Sts2.Core.Models.AbstractModel].GetProperty('IsMutable').SetValue($card,$true)
    $card.Owner = $me
    $tags = [Collections.Generic.HashSet[MegaCrit.Sts2.Core.Entities.Cards.CardTag]]::new()
    [void]$tags.Add($tag)
    Field $card ([MegaCrit.Sts2.Core.Models.CardModel]) '_tags' $tags
    $play = [MegaCrit.Sts2.Core.Entities.Cards.CardPlay]::new()
    $play.Card = $card
    $play.Player = $me
    $entries.Add([MegaCrit.Sts2.Core.Combat.History.Entries.CardPlayStartedEntry]::new($play,$state.RoundNumber,$state.CurrentSide,$history,$players))
}
function Check($expected,$used) {
    if ($bits.Invoke($null,@($me)) -ne $expected) {throw "SpireNet melody bits expected $expected"}
    $mask = 0
    foreach ($name in 'PlayedKi','PlayedCho','PlayedWah') {
        $mask = 2*$mask + [int]$obs.GetMethod($name,[Reflection.BindingFlags]'NonPublic,Static').Invoke($null,@($me))
    }
    if ($mask -ne $expected -or $obs.GetMethod('UsedThisTurn',[Reflection.BindingFlags]'NonPublic,Static').Invoke($null,@($baton)) -ne $used) {throw "AlphaDefect melody bits or Baton state at $expected"}
}
Check 0 $false
Play Wah
Check 1 $false
Play Cho
Play Ki
Check 7 $false
[void]$paid.Add(0)
Check 7 $true
$entries.Add([MegaCrit.Sts2.Core.Combat.History.Entries.MelodiesLostEntry]::new($me,$state.RoundNumber,$state.CurrentSide,$history,$players))
Check 0 $false
Play Ki
Check 4 $false
Play Cho
Play Wah
Check 7 $false
[void]$paid.Add(1)
Check 7 $true
'PASS melody gain, clear, regain and two Baton completions in one turn'
