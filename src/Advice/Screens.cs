using System.Reflection;
using System.Runtime.CompilerServices;
using HarmonyLib;
using MegaCrit.Sts2.Core.Commands;
using MegaCrit.Sts2.Core.GameActions.Multiplayer;
using Godot;
using MegaCrit.Sts2.Core.CardSelection;
using MegaCrit.Sts2.Core.Combat;
using MegaCrit.Sts2.Core.Entities.CardRewardAlternatives;
using MegaCrit.Sts2.Core.Entities.Cards;
using MegaCrit.Sts2.Core.Entities.Creatures;
using MegaCrit.Sts2.Core.Entities.Merchant;
using MegaCrit.Sts2.Core.Entities.Players;
using MegaCrit.Sts2.Core.Entities.Potions;
using MegaCrit.Sts2.Core.Map;
using MegaCrit.Sts2.Core.Models;
using MegaCrit.Sts2.Core.Nodes;
using MegaCrit.Sts2.Core.Nodes.Cards.Holders;
using MegaCrit.Sts2.Core.Nodes.Combat;
using MegaCrit.Sts2.Core.Nodes.CommonUi;
using MegaCrit.Sts2.Core.Nodes.Events;
using MegaCrit.Sts2.Core.Events.Custom.CrystalSphereEvent;
using MegaCrit.Sts2.Core.Nodes.Events.Custom.CrystalSphere;
using MegaCrit.Sts2.Core.Nodes.RestSite;
using MegaCrit.Sts2.Core.Nodes.Relics;
using MegaCrit.Sts2.Core.Nodes.Rewards;
using MegaCrit.Sts2.Core.Nodes.Rooms;
using MegaCrit.Sts2.Core.Nodes.Screens;
using MegaCrit.Sts2.Core.Nodes.Screens.CardSelection;
using MegaCrit.Sts2.Core.Nodes.Screens.Map;
using MegaCrit.Sts2.Core.Nodes.Screens.ScreenContext;
using MegaCrit.Sts2.Core.Nodes.Screens.Shops;
using MegaCrit.Sts2.Core.Nodes.Screens.TreasureRoomRelic;
using MegaCrit.Sts2.Core.Rewards;
using MegaCrit.Sts2.Core.Runs;
using SpireHost.Driver.Combat;
using Sts2Headless;

namespace AlphaDefectAdvisor;

internal sealed class SelectionChanged(string reason) : Exception(reason);

internal static class Screens
{
    static readonly Func<Task> NoAction = () => Task.CompletedTask;
    static Choice Offer(ActionKind kind, string label, object? a = null, object? b = null, string? key = null, float f0 = 0) =>
        new(label, NoAction) { Kind = kind, A = a, B = b, Key = key, F0 = f0 };

    internal static IEnumerable<T> Visible<T>(Node parent) where T : Control
    {
        foreach (Node n in parent.GetChildren())
        {
            if (n.IsQueuedForDeletion() || (n is CanvasItem item && !item.IsVisibleInTree())) continue;
            if (n is T match) yield return match;
            foreach (var child in Visible<T>(n)) yield return child;
        }
    }

    static readonly Dictionary<(Type, string), FieldInfo?> ScreenFields = new();
    internal static T? Field<T>(object obj, string name)
    {
        var key = (obj.GetType(), name);
        if (!ScreenFields.TryGetValue(key, out var field))
        {
            for (var t = key.Item1; t != null && field == null; t = t.BaseType)
                field = t.GetField(name, BindingFlags.NonPublic | BindingFlags.Instance | BindingFlags.DeclaredOnly);
            ScreenFields[key] = field;
        }
        return field == null ? default : (T?)field.GetValue(obj);
    }

    internal static bool IsReviewScreen() => ActiveScreenContext.Instance.GetCurrentScreen()
        is NMapScreen or NEventRoom or NRestSiteRoom or NCardRewardSelectionScreen or NRewardsScreen;

    public static Decision? ReadForModel(Player me, RunSession view, bool spireNet, bool driving = false)
    {
        var state = RunSession.State;
        if (!ReferenceEquals(me, RunSession.TryAdvicePlayer(state)) || NGame.Instance?.Transition?.InTransition == true ||
            NMapScreen.Instance?.IsTraveling == true) return null;
        view.Selecting = null;
        view.SelectedIndices = [];
        RewardsFlow.Pending = null;
        var screen = ActiveScreenContext.Instance.GetCurrentScreen();
        if (screen is not NCardRewardSelectionScreen) { RewardsFlow.ActiveSet = null; RewardsFlow.ActiveChoice = null; }
        Decision? d = screen switch
        {
            NMapScreen { IsOpen: true, IsTravelEnabled: true, IsTraveling: false } map => Map(map),
            NCombatRoom when NPlayerHand.Instance is { IsInCardSelection: true } hand => HandSelect(hand, view),
            NCombatRoom when NPlayerHand.Instance is { InCardPlay: false } && CombatManager.Instance.IsInProgress => Combat(me, spireNet),
            NEventRoom ev => Event(ev),
            NCrystalSphereScreen sphere => Divination(sphere),
            NRestSiteRoom rest => Rest(rest),
            NMerchantInventory { IsOpen: true, _isInputBlocked: false, Inventory: {} inv } => Shop(me, inv),
            NCardRewardSelectionScreen reward => Cards(reward),
            NRewardsScreen rewards => Rewards(rewards, me),
            NChooseACardSelectionScreen single => ChooseOne(single, view),
            NCardGridSelectionScreen grid => GridSelect(grid, view),
            NChooseABundleSelectionScreen bundle => Bundles(bundle, spireNet),
            NChooseARelicSelection relic when driving => Relics(relic),
            NTreasureRoom room => Treasure(room, spireNet),
            _ => null
        };
        if (d == null || d.Choices.Count == 0) return null;
        if (d.Kind == DecisionKind.CardSelect)
            selections.Add(d, CaptureSelection(screen!, view, d));
        if (d.Kind is DecisionKind.Map or DecisionKind.RestSite or DecisionKind.Rewards or DecisionKind.Shop or DecisionKind.Event or DecisionKind.Treasure)
            Potions(d, me, false, spireNet);
        return d;
    }

    static Decision Map(NMapScreen map)
    {
        var points = Visible<NMapPoint>(map).Where(n => n.State == MapPointState.Travelable && n.IsEnabled)
            .OrderBy(n => n.Point.coord.col).ToList();
        var d = new Decision(DecisionKind.Map);
        for (int i = 0; i < points.Count; i++)
        {
            var p = points[i].Point;
            string room = p.PointType.ToString() switch {
                "Monster" => Ui.T("普通战斗", "Monster"), "Elite" => Ui.T("精英", "Elite"), "RestSite" => Ui.T("营火", "Rest site"), "Shop" => Ui.T("商店", "Shop"),
                "Treasure" => Ui.T("宝箱", "Treasure"), "Unknown" => Ui.T("问号", "Unknown"), "Boss" => Ui.T("首领", "Boss"), "Ancient" => Ui.T("古神", "Ancient"), var t => t
            };
            d.Choices.Add(Offer(ActionKind.MapMove, (Ui.Chinese ? $"走{room} · 可选路线从左数第{i + 1}条" : $"{room} · path {i + 1} from left"), p));
        }
        return d;
    }

    static Decision? Combat(Player me, bool spireNet)
    {
        if (me.PlayerCombatState is not { Phase: PlayerTurnPhase.Play } pcs) return null;
        var manager = CombatManager.Instance;
        var run = RunManager.Instance;
        if (CombatReadiness.Engine(manager, run, out _) != SpireHost.Driver.NotReady.Ready ||
            CombatReadiness.Seat(manager, run, me, true) != SpireHost.Driver.NotReady.Ready) return null;
        var combat = spireNet ? new SpireHost.Driver.CombatContext() : null;
        var seat = combat?.SeatSlot(RunSession.State.GetPlayerSlotIndex(me), me);
        var d = new Decision(DecisionKind.Combat) { CombatContext = combat, Context = (Ui.Chinese ? $"第{pcs.TurnNumber}回合" : $"Turn {pcs.TurnNumber}") };
        var creatures = me.Creature.CombatState!.Creatures.Where(c => c.IsAlive).ToList();
        var hand = NPlayerHand.Instance!.ActiveHolders.Select(h => h.CardModel).ToList();
        foreach (var c in pcs.Hand.Cards)
        {
            bool playable = c.CanPlay(out var reason, out _);
            seat?.HandPlayable.Add(playable);
            seat?.HandReason.Add(reason);
            if (!playable) continue;
            var pos = hand.IndexOf(c);
            string which = pos >= 0 && hand.Count(h => h?.Title == c.Title) > 1 ? (Ui.Chinese ? $"（手牌{pos+1}）" : $" (hand {pos+1})") : "";
            foreach (var t in creatures.Cast<Creature?>().Prepend(null))
                if (c.IsValidTarget(t) && (t == null || t.IsHittable &&
                    (c.TargetType != TargetType.AnyAlly || t.IsPlayer && !ReferenceEquals(t, me.Creature))))
                    d.Choices.Add(Offer(ActionKind.PlayCard, $"{c.Title}{which}{Target(t, me)}", c, t));
        }
        Potions(d, me, true, spireNet);
        d.Choices.Add(Offer(ActionKind.EndTurn, Ui.T("结束回合", "End turn")));
        return d;
    }

    static string Target(Creature? t, Player me) => t == null ? "" :
        ReferenceEquals(t, me.Creature) ? Ui.T(" → 自己"," → Self") :
        t.Player is { } ally ? $" → P{RunSession.State.GetPlayerSlotIndex(ally) + 1} {ally.Character.Title.GetFormattedText()}" :
        (Ui.Chinese ? $" → {t.Monster?.Title.GetFormattedText()}（{t.CurrentHp} HP · #{t.CombatId}）" : $" → {t.Monster?.Title.GetFormattedText()} ({t.CurrentHp} HP · #{t.CombatId})");

    static void Potions(Decision d, Player me, bool combat, bool spireNet)
    {
        if (!me.CanUseOrRemovePotions || me.Creature.IsDead || RunManager.Instance.IsPotionUseLocked) {
            d.Choices.RemoveAll(c => c.Kind == ActionKind.DiscardPotion);
            return;
        }
        foreach (var p in me.Potions.Where(p => !p.IsQueued && !p.HasBeenRemovedFromState))
        {
            if (spireNet && !d.Choices.Any(c => c.Kind == ActionKind.DiscardPotion && ReferenceEquals(c.A, p)))
                d.Choices.Add(Offer(ActionKind.DiscardPotion, Ui.T($"丢弃{p.Title.GetFormattedText()}", $"Discard {p.Title.GetFormattedText()}"), p));
            if (!p.PassesCustomUsabilityCheck || (p.Usage != PotionUsage.AnyTime && (!combat || p.Usage != PotionUsage.CombatOnly))) continue;
            if (combat) {
                foreach (var t in me.Creature.CombatState!.Creatures.Where(c => c.IsAlive).Cast<Creature?>().Prepend(null))
                    if (p.IsValidTarget(t) && p.TargetType != TargetType.TargetedNoCreature && (p.TargetType != TargetType.AnyAlly || t?.IsPlayer == true) &&
                        (t == null || !t.IsEnemy || t.IsHittable))
                        d.Choices.Add(Offer(ActionKind.UsePotion, (Ui.Chinese ? $"使用{p.Title.GetFormattedText()}{Target(t, me)}" : $"Use {p.Title.GetFormattedText()}{Target(t, me)}"), p, t));
            } else if (p.TargetType != TargetType.AnyEnemy && !p.CanThrowAtAlly() &&
                p.IsValidTarget(p.TargetType == TargetType.TargetedNoCreature ? null : me.Creature))
                d.Choices.Add(Offer(ActionKind.UsePotion, (Ui.Chinese ? $"使用{p.Title.GetFormattedText()}" : $"Use {p.Title.GetFormattedText()}"), p));
        }
    }

    static Decision Event(NEventRoom screen)
    {
        var d = new Decision(DecisionKind.Event);
        foreach (var b in Visible<NEventOptionButton>(screen).Where(b => b.IsEnabled && !b.Option.IsLocked)) {
            var o = b.Option;
            object? tip = o.HoverTips?.Select(t => t switch {
                MegaCrit.Sts2.Core.HoverTips.CardHoverTip ct => (object?)ct.Card,
                MegaCrit.Sts2.Core.HoverTips.HoverTip ht => ht.CanonicalModel, _ => null
            }).FirstOrDefault(m => m is CardModel or PotionModel || m is RelicModel r && r.Id != o.Relic?.Id);
            d.Choices.Add(Offer(ActionKind.EventOption, o.Title.GetFormattedText(), o, tip));
        }
        return d;
    }

    static Decision? Divination(NCrystalSphereScreen screen)
    {
        if (Field<CrystalSphereMinigame>(screen, "_entity") is not {} board) return null;
        var decision = new Decision(DecisionKind.Minigame) { Sphere = board };
        if (board.IsFinished) {
            if (screen.GetNode<NProceedButton>("%ProceedButton") is { IsEnabled: true } proceed && proceed.IsVisibleInTree())
                decision.Add(ActionKind.Leave, Ui.T("继续前进", "Proceed"), NoAction);
            return decision;
        }
        for (int x = 0; x < board.GridSize.X; x++) {
            for (int y = 0; y < board.GridSize.Y; y++) {
                if (!board.cells[x, y].IsHidden) continue;
                string position = Ui.T($"第{y + 1}行，第{x + 1}列", $"row {y + 1}, column {x + 1}");
                decision.Add(ActionKind.MinigameCell, Ui.T("小占卜", "Small divination") + " · " + position, NoAction, f0:x, f1:y, f2:0);
                decision.Add(ActionKind.MinigameCell, Ui.T("大占卜", "Big divination") + " · " + position, NoAction, f0:x, f1:y, f2:1);
            }
        }
        return decision;
    }

    static Decision Rest(NRestSiteRoom room)
    {
        var d = new Decision(DecisionKind.RestSite);
        foreach (var b in Visible<NRestSiteButton>(room).Where(b => b.IsEnabled && b.Option.IsEnabled))
            d.Choices.Add(Offer(ActionKind.RestOption, b.Option.Title.GetFormattedText(), b.Option));
        if (Visible<NProceedButton>(room).Any(b => b.IsEnabled)) d.Choices.Add(Offer(ActionKind.Leave, Ui.T("继续前进", "Proceed")));
        return d;
    }

    static Decision Shop(Player me, MerchantInventory inventory)
    {
        var d = new Decision(DecisionKind.Shop);
        foreach (var entry in inventory.AllEntries.Where(e => e.IsStocked && e is not MerchantCardRemovalEntry { Used: true })) {
            object? item = entry switch { MerchantCardEntry c => c.CreationResult?.Card, MerchantRelicEntry r => r.Model,
                MerchantPotionEntry p => p.Model!, _ => entry };
            if (item == null) continue;
            if (!entry.EnoughGold) { d.Locked.Add((item, entry.Cost)); continue; }
            if (item is PotionModel && !me.HasOpenPotionSlots) {
                d.Shown.Add((item, Zone.Offer, entry.Cost)); continue;
            }
            string label = item switch { CardModel c => c.Title, RelicModel r => r.Title.GetFormattedText(),
                PotionModel p => p.Title.GetFormattedText(), _ => Ui.T("移除一张牌", "Remove a card") };
            d.Choices.Add(Offer(ActionKind.Buy, (Ui.Chinese ? $"{label} · {entry.Cost}金币" : $"{label} · {entry.Cost} gold"), item, f0: entry.Cost));
        }
        if (d.Shown.Any(x => x.Obj is PotionModel) && me.CanUseOrRemovePotions)
            foreach (var p in me.Potions) d.Choices.Add(Offer(ActionKind.DiscardPotion, (Ui.Chinese ? $"丢弃{p.Title.GetFormattedText()}" : $"Discard {p.Title.GetFormattedText()}"), p));
        d.Choices.Add(Offer(ActionKind.Leave, Ui.T("离开商店", "Leave shop")));
        return d;
    }

    static Decision Cards(NCardRewardSelectionScreen screen)
    {
        var d = new Decision(DecisionKind.CardReward);
        var cards = Field<IReadOnlyList<CardCreationResult>>(screen, "_options")!;
        foreach (var c in cards) d.Choices.Add(Offer(ActionKind.PickCardReward, (Ui.Chinese ? $"拿{c.Card.Title}" : $"Take {c.Card.Title}"), c.Card));
        foreach (var alt in Field<IReadOnlyList<CardRewardAlternative>>(screen, "_extraOptions")!)
            d.Choices.Add(Offer(ActionKind.CardRewardAlt, alt.Title.GetFormattedText(), key: Vocab.Alt(alt.OptionId)));
        if (RewardsFlow.ActiveSet is {} set) {
            RewardsFlow.ActiveChoice = set.Rewards.OfType<CardReward>().FirstOrDefault(r => r.Cards.Any(c => cards.Any(o => o.Card == c)));
            foreach (var r in RewardsFlow.Unclaimed(set, null, RewardsFlow.ActiveChoice)) {
                d.Shown.Add((r, Zone.Offer, 0));
                if (r is CardReward other) foreach (var c in other.Cards) d.Shown.Add((c, Observation.RewardZone(set, other), 0));
            }
        }
        return d;
    }

    // Use the reward set, not the order or enabled state of its buttons. A
    // disabled button can still be resolving gold or an on-obtain relic effect.
    internal static Reward? NextCombatReward(IEnumerable<Reward> rewards, bool gold, bool relics)
    {
        Reward? firstGold = null;
        foreach (var reward in rewards) {
            if (reward.SuccessfullySelected || reward.ParentRewardSet != null) continue;
            // On-obtain effects such as Bowler Hat can change the payout.
            if (relics && reward is RelicReward) return reward;
            if (gold && reward is GoldReward) firstGold ??= reward;
        }
        return firstGold;
    }

    static readonly System.Runtime.CompilerServices.ConditionalWeakTable<Reward, object> claimed = new();
    internal static string ClaimCombatReward(RewardsSet set, Reward reward)
    {
        string waiting = Ui.T("等待奖励结算…", "Waiting for rewards…");
        if (NGame.Instance?.Transition?.InTransition == true ||
            ActiveScreenContext.Instance.GetCurrentScreen() is not NRewardsScreen screen ||
            !ReferenceEquals(Field<RewardsSet>(screen, "_rewardsSet"), set) ||
            reward.SuccessfullySelected || !set.Rewards.Contains(reward)) return waiting;
        var button = Visible<NRewardButton>(screen).FirstOrDefault(b => ReferenceEquals(b.Reward, reward));
        if (button == null || !button.IsEnabled) return waiting;
        string name = reward.Description.GetFormattedText();
        if (claimed.TryGetValue(reward, out _))
            return Ui.T($"请确认领取{name}", $"Please finish claiming {name}");
        claimed.Add(reward, new object());
        button.ForceClick();
        return Ui.T($"领取{name}", $"Claim {name}");
    }

    static Decision Rewards(NRewardsScreen screen, Player me)
    {
        var d = new Decision(DecisionKind.Rewards);
        var set = Field<RewardsSet>(screen, "_rewardsSet")!;
        var available = new List<Reward>();
        RewardsFlow.Pending = new(set, available);
        RewardsFlow.ActiveSet = set;
        foreach (var button in Visible<NRewardButton>(screen)) {
            if (!button.IsEnabled || button.Reward is not { SuccessfullySelected: false } reward) continue;
            available.Add(reward);
            // A completed skip remains clickable for manual reconsideration.
            // Do not send F7 back into that same completed choice.
            if (reward is not CardReward || set.DisallowSkipping || !screen._skippedRewardButtons.Contains(button))
                d.Choices.Add(Offer(ActionKind.TakeReward, reward.Description.GetFormattedText(), reward));
            if (reward is CardReward cr) foreach (var c in cr.Cards) d.Shown.Add((c, Observation.RewardZone(set, cr), 0));
        }
        if (!me.HasOpenPotionSlots && set.Rewards.Any(r => r is PotionReward && !r.SuccessfullySelected)) {
            d.Choices.RemoveAll(c => c.A is PotionReward);
            foreach (var r in set.Rewards.OfType<PotionReward>().Where(r => !r.SuccessfullySelected && r.Potion != null)) d.Shown.Add((r, Zone.Offer, 0));
            if (me.CanUseOrRemovePotions) foreach (var p in me.Potions) d.Choices.Add(Offer(ActionKind.DiscardPotion, (Ui.Chinese ? $"丢弃{p.Title.GetFormattedText()}" : $"Discard {p.Title.GetFormattedText()}"), p));
        }
        if (Visible<NProceedButton>(screen).Any(b => b.IsEnabled)) d.Choices.Add(Offer(ActionKind.Leave, Ui.T("继续前进", "Proceed")));
        return d;
    }

    static Decision Relics(NChooseARelicSelection screen)
    {
        var d = new Decision(DecisionKind.Treasure);
        if (screen._screenComplete) return d;
        foreach (var holder in Visible<NRelicBasicHolder>(screen).Where(h => h.IsEnabled && h.Relic.Model != null))
            d.Choices.Add(Offer(ActionKind.PickRelic, holder.Relic.Model!.Title.GetFormattedText(), holder.Relic.Model));
        if (screen._skipButton.IsVisibleInTree() && screen._skipButton.IsEnabled)
            d.Choices.Add(Offer(ActionKind.SkipRelic, Ui.T("跳过遗物", "Skip relic")));
        return d;
    }

    static Decision Treasure(NTreasureRoom room, bool spireNet)
    {
        var d = new Decision(DecisionKind.Treasure);
        if (spireNet && room._chestButton is { IsEnabled: true } chest && chest.IsVisibleInTree())
            d.Choices.Add(Offer(ActionKind.OpenChest, Ui.T("打开宝箱", "Open chest")));
        foreach (var h in Visible<NTreasureRoomRelicHolder>(room).Where(h => TreasureRelicReady(h) && h.Relic.Model != null))
            d.Choices.Add(Offer(ActionKind.PickRelic, h.Relic.Model!.Title.GetFormattedText(), h.Relic.Model));
        if (Visible<NProceedButton>(room).Any(b => b.IsEnabled)) d.Choices.Add(Offer(ActionKind.SkipRelic, Ui.T("跳过遗物", "Skip relic")));
        return d;
    }

    // The game ignores early picks while the relics animate in, even if IsEnabled is true.
    internal static bool TreasureRelicReady(NTreasureRoomRelicHolder holder) =>
        holder.IsEnabled && holder.MouseFilter != Control.MouseFilterEnum.Ignore;

    static Decision Bundles(NChooseABundleSelectionScreen screen, bool spireNet)
    {
        var d = new Decision(DecisionKind.Bundle);
        var packs = Field<IReadOnlyList<IReadOnlyList<CardModel>>>(screen, "_bundles")!;
        for (int i = 0; i < packs.Count; i++) {
            foreach (var c in packs[i]) d.Shown.Add((c, i == 0 ? Zone.Pack1 : Zone.Pack2, 0));
            d.Choices.Add(Offer(ActionKind.PickBundle, (Ui.Chinese ? $"第{i + 1}组 · {string.Join("、", packs[i].Select(c => c.Title))}" : $"Bundle {i + 1} · {string.Join(", ", packs[i].Select(c => c.Title))}"), packs[i].FirstOrDefault(), f0: i));
        }
        if (spireNet && screen._canSkip) d.Choices.Add(Offer(ActionKind.Leave, Ui.T("跳过", "Skip")));
        return d;
    }

    static Decision HandSelect(NPlayerHand hand, RunSession view)
    {
        var found = hand.ActiveHolders.Where(h => h.IsVisibleInTree()).Select(h => h.CardModel)
            .Where(c => c != null && (hand._currentSelectionFilter?.Invoke(c) ?? true)).ToList();
        return Selection(hand, found!, view, hand.CurrentMode.ToString().Contains("Upgrade") ? "FromHandForUpgrade" : "FromHand");
    }

    // The command and its live overlay retain the same ordered options list.
    // Keep the source scoped to that choice, even after a potion leaves the belt.
    static readonly ConditionalWeakTable<IReadOnlyList<CardModel>, SelectInfo> chooseOneInfo = new();

    [HarmonyPatch(typeof(CardSelectCmd), nameof(CardSelectCmd.FromChooseACardScreen))]
    internal static class ChooseOneSource
    {
        static void Prefix(PlayerChoiceContext context, IReadOnlyList<CardModel> cards)
        {
            if (RunSession.TryAdvicePlayer(RunSession.State) == null) return;
            chooseOneInfo.AddOrUpdate(cards, new(null, null, nameof(CardSelectCmd.FromChooseACardScreen), null,
                PromptSource(context)));
        }
    }

    static AbstractModel? PromptSource(PlayerChoiceContext? context) =>
        context?.LastInvolvedModel ?? (context as HookPlayerChoiceContext)?.Source ??
        (context as BranchingPlayerChoiceContext)?.Source;

    // A pile/hand overlay does not retain the command that opened it. Capture the
    // source before the first await, and only use it while that player's command
    // is still waiting for the matching kind of selection.
    [HarmonyPatch]
    internal static class SelectionSource
    {
        sealed record Pending(string Kind, AbstractModel? Source, Task Lifetime);
        static readonly ConditionalWeakTable<Player, List<Pending>> active = new();

        static string? Kind(string method) => method switch {
            "FromCombatPile" => "pile",
            "FromHand" or "FromHandForDiscard" or "FromHandForUpgrade" => "hand",
            "FromSimpleGrid" or "FromSimpleGridForRewards" => "grid",
            _ => null
        };

        static IEnumerable<MethodBase> TargetMethods() =>
            typeof(CardSelectCmd).GetMethods(BindingFlags.Public | BindingFlags.Static)
                .Where(m => Kind(m.Name) != null && typeof(Task).IsAssignableFrom(m.ReturnType) &&
                    m.GetParameters().Any(p => p.ParameterType == typeof(Player)));

        static void Prefix(object[] __args, out AbstractModel? __state) =>
            __state = __args.OfType<AbstractModel>().FirstOrDefault() ??
                      PromptSource(__args.OfType<PlayerChoiceContext>().FirstOrDefault());

        static void Postfix(MethodBase __originalMethod, object[] __args, AbstractModel? __state, Task __result)
        {
            if (__result == null || __result.IsCompleted || __args.OfType<Player>().FirstOrDefault() is not {} player) return;
            var prompts = active.GetOrCreateValue(player);
            prompts.RemoveAll(p => p.Lifetime.IsCompleted);
            prompts.Add(new(Kind(__originalMethod.Name)!, __state, __result));
        }

        internal static AbstractModel? Current(Player? player, string method)
        {
            if (player == null || !active.TryGetValue(player, out var prompts)) return null;
            prompts.RemoveAll(p => p.Lifetime.IsCompleted);
            return prompts.LastOrDefault(p => p.Kind == Kind(method))?.Source;
        }
    }

    static Decision? ChooseOne(NChooseACardSelectionScreen screen, RunSession view)
    {
        var cards = Field<IReadOnlyList<CardModel>>(screen, "_cards");
        if (cards is not { Count: > 0 } || Field<bool>(screen, "_screenComplete") || Time.GetTicksMsec() - screen._openedTicks <= 350 ||
            Field<NPeekButton>(screen, "_peekButton")?.IsPeeking == true) return null;

        bool canSkip = screen._canSkip && screen._skipButton.IsEnabled && screen._skipButton.IsVisibleInTree();
        chooseOneInfo.TryGetValue(cards, out var info);
        view.Selecting = new(cards.ToArray(), canSkip ? 0 : 1, 1, false,
            info ?? new(null, null, nameof(CardSelectCmd.FromChooseACardScreen), null));
        var decision = new Decision(DecisionKind.CardSelect);
        foreach (var card in cards) decision.Choices.Add(Offer(ActionKind.SelectCard, card.Title, card));
        // In the paper encoder, skipping is confirming an empty selection.
        if (canSkip) decision.Choices.Add(Offer(ActionKind.ConfirmSelection, Ui.T("跳过", "Skip")));
        return decision;
    }

    // Keep all physical cards, including duplicates coalesced later for scoring.
    // Matching a label, position or number of selected cards is insufficient.
    internal sealed record SelectionState(object Screen, object Prompt, object? Preview, object? Mapper,
        CardModel[] Options, int[] Selected, (ActionKind Kind, object? Target)[] Actions)
    {
        internal bool Matches(SelectionState? other) => other != null &&
            ReferenceEquals(Screen,other.Screen) && ReferenceEquals(Prompt,other.Prompt) &&
            ReferenceEquals(Preview,other.Preview) && ReferenceEquals(Mapper,other.Mapper) &&
            Options.SequenceEqual(other.Options,ReferenceEqualityComparer.Instance) &&
            Selected.SequenceEqual(other.Selected) && Actions.Length == other.Actions.Length &&
            Actions.Zip(other.Actions).All(pair => pair.First.Kind == pair.Second.Kind &&
                ReferenceEquals(pair.First.Target,pair.Second.Target));
    }

    static readonly ConditionalWeakTable<Decision,SelectionState> selections = new();
    internal static SelectionState? SelectionOf(Decision d) => selections.TryGetValue(d,out var state) ? state : null;

    static Control? ActivePreview(Node screen) =>
        new[] { "_previewContainer", "_upgradeSinglePreviewContainer", "_upgradeMultiPreviewContainer",
            "_enchantSinglePreviewContainer", "_enchantMultiPreviewContainer" }
            .Select(name => Field<Control>(screen, name)).FirstOrDefault(p => p?.IsVisibleInTree() == true);

    static SelectionState CaptureSelection(IScreenContext screen, RunSession view, Decision d)
    {
        object prompt = screen;
        if (screen is NCardGridSelectionScreen grid) prompt = grid._completionSource;
        if (screen is NCombatRoom && NPlayerHand.Instance?._selectionCompletionSource is {} hand) prompt = hand;
        var options = view.Selecting?.Options.ToArray() ?? throw new SelectionChanged("Missing card list");
        if (screen is NDeckTransformSelectScreen) {
            var player = RunSession.TryAdvicePlayer(RunSession.State) ?? throw new SelectionChanged("Player changed");
            var deck = PileType.Deck.GetPile(player).Cards.ToHashSet<CardModel>(ReferenceEqualityComparer.Instance);
            foreach (var card in options)
                if (!deck.Contains(card)) throw new SelectionChanged($"Transform choice no longer in the local deck: {card}");
        }
        return new(screen,prompt,screen is NCardGridSelectionScreen g ? ActivePreview(g) : null,
            (screen as NDeckTransformSelectScreen)?._cardToTransformation,options,view.SelectedIndices.ToArray(),
            d.Choices.Select(c=>(c.Kind,c.A)).ToArray());
    }

    internal static void CheckSelection(Decision decision, IScreenContext? screen, Choice choice)
    {
        var before = SelectionOf(decision);
        if (before == null || !ReferenceEquals(screen,before.Screen) ||
            !ReferenceEquals(screen,ActiveScreenContext.Instance.GetCurrentScreen()))
            throw new SelectionChanged("Active card screen changed");
        var fresh = new RunSession();
        var now = screen switch {
            NCardGridSelectionScreen grid => GridSelect(grid,fresh),
            NChooseACardSelectionScreen one => ChooseOne(one,fresh),
            NCombatRoom when NPlayerHand.Instance is {IsInCardSelection:true} hand => HandSelect(hand,fresh),
            _ => null
        };
        if (now == null || !before.Matches(CaptureSelection(screen!,fresh,now)) ||
            !now.Choices.Any(c=>c.Kind==choice.Kind && ReferenceEquals(c.A,choice.A)))
            throw new SelectionChanged($"Selection changed before input: {choice.Kind} {choice.A}");
    }

    static Decision? GridSelect(NCardGridSelectionScreen screen, RunSession view)
    {
        if (screen._completionSource.Task.IsCompleted || screen._peekButton.IsPeeking) return null;
        var cards = Field<IReadOnlyList<CardModel>>(screen, "_cards") ?? [];
        if (screen is NCombatPileCardSelectScreen)
            cards = Visible<NGridCardHolder>(screen).Select(h => h.CardModel).Distinct().ToList();
        var method = screen switch { NDeckUpgradeSelectScreen => "FromDeckForUpgrade", NDeckEnchantSelectScreen => "FromDeckForEnchantment",
            NDeckTransformSelectScreen => "FromDeckForTransform", NCombatPileCardSelectScreen => "FromCombatPile", _ => "FromDeckGeneric" };
        return Selection(screen, cards, view, method);
    }

    static Decision Selection(Node screen, IReadOnlyList<CardModel> cards, RunSession view, string method)
    {
        var prefs = Field<CardSelectorPrefs>(screen, "_prefs");
        var selected = (Field<IEnumerable<CardModel>>(screen, "_selectedCards") ?? [])
            .ToHashSet<CardModel>(ReferenceEqualityComparer.Instance);
        var options = cards.Concat(selected).Distinct<CardModel>(ReferenceEqualityComparer.Instance).ToList();
        // Once the smith screen is open, rank the actual upgrades. The player
        // can still use the game's Back button to reconsider the camp action.
        bool smith = screen is NDeckUpgradeSelectScreen && RunSession.State?.CurrentRoom is MegaCrit.Sts2.Core.Rooms.RestSiteRoom && options.Count > 0;
        bool cancelable = prefs.Cancelable && !smith;
        view.Selecting = new(options, prefs.MinSelect, prefs.MaxSelect, cancelable,
            new(prefs.Prompt?.LocTable, prefs.Prompt?.LocEntryKey, method, Field<EnchantmentModel>(screen, "_enchantment"),
                SelectionSource.Current(RunSession.TryAdvicePlayer(RunSession.State),
                    screen is NSimpleCardSelectScreen ? "FromSimpleGrid" : method)));
        view.SelectedIndices = options.Select((c,i) => selected.Contains(c) ? i : -1).Where(i => i >= 0).ToList();
        var d = new Decision(DecisionKind.CardSelect) { Selected = selected.Count };
        // Grid and preview each have a check mark. While a preview is open,
        // underlying grid buttons can still be visible and enabled.
        var preview = ActivePreview(screen);
        var confirms = Visible<NConfirmButton>(preview ?? screen).Where(b => b.IsEnabled).Take(2).ToArray();
        if (confirms.Length > 1) throw new SelectionChanged("Multiple active confirm buttons in the same selection layer");
        var confirm = confirms.SingleOrDefault();
        if (preview != null) {
            if (confirm != null && selected.Count >= prefs.MinSelect && selected.Count != 0)
                d.Choices.Add(Offer(ActionKind.ConfirmSelection, Ui.T("确认选择", "Confirm"), confirm));
            return d;
        }
        bool upgrade = method.Contains("ForUpgrade");
        if (selected.Count < prefs.MaxSelect)
            foreach (var c in options.Where(c => !selected.Contains(c)))
                d.Choices.Add(Offer(ActionKind.SelectCard, c.Title, c, upgrade ? Observation.UpgradedCopy(c) : null));
        if (selected.Count >= prefs.MinSelect && confirm != null)
            d.Choices.Add(Offer(ActionKind.ConfirmSelection, Ui.T("确认选择", "Confirm"), confirm));
        if (cancelable && selected.Count == 0) {
            var back = Visible<NBackButton>(screen).Where(b=>b.IsEnabled).Take(2).ToArray();
            if (back.Length==1) d.Choices.Add(Offer(ActionKind.Leave, Ui.T("取消选择", "Cancel"),back[0]));
        }
        return d;
    }
}
