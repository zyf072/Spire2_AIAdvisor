using Godot;
using MegaCrit.Sts2.Core.Combat;
using MegaCrit.Sts2.Core.Rooms;
using MegaCrit.Sts2.Core.Entities.Cards;
using MegaCrit.Sts2.Core.Entities.Merchant;
using MegaCrit.Sts2.Core.Entities.Players;
using MegaCrit.Sts2.Core.Events.Custom.CrystalSphereEvent;
using MegaCrit.Sts2.Core.GameActions;
using MegaCrit.Sts2.Core.Map;
using MegaCrit.Sts2.Core.Models;
using MegaCrit.Sts2.Core.Nodes;
using MegaCrit.Sts2.Core.Nodes.Cards;
using MegaCrit.Sts2.Core.Nodes.Cards.Holders;
using MegaCrit.Sts2.Core.Nodes.CommonUi;
using MegaCrit.Sts2.Core.Nodes.Debug;
using MegaCrit.Sts2.Core.Nodes.Events;
using MegaCrit.Sts2.Core.Nodes.Events.Custom;
using MegaCrit.Sts2.Core.Nodes.Events.Custom.CrystalSphere;
using MegaCrit.Sts2.Core.Nodes.Ftue;
using MegaCrit.Sts2.Core.Nodes.GodotExtensions;
using MegaCrit.Sts2.Core.Nodes.Relics;
using MegaCrit.Sts2.Core.Nodes.RestSite;
using MegaCrit.Sts2.Core.Nodes.Rewards;
using MegaCrit.Sts2.Core.Nodes.Rooms;
using MegaCrit.Sts2.Core.Nodes.Screens;
using MegaCrit.Sts2.Core.Nodes.Screens.CardSelection;
using MegaCrit.Sts2.Core.Nodes.Screens.Map;
using MegaCrit.Sts2.Core.Nodes.Screens.ScreenContext;
using MegaCrit.Sts2.Core.Nodes.Screens.Shops;
using MegaCrit.Sts2.Core.Nodes.Screens.TreasureRoomRelic;
using MegaCrit.Sts2.Core.Runs;
using Sts2Headless;

namespace AlphaDefectAdvisor;

internal enum ReviewPause { None, Cards, Shop }

internal sealed class RunPilot
{
    public bool Active { get; private set; }
    const ulong ReviewMilliseconds = 5000;
    public ReviewPause Pause { get; private set; }
    ulong lastAction, selectionOpened;
    IScreenContext? selectionPrompt;
    NMerchantInventory? reviewedShop;
    ulong shopReadyAt;
    object? lastTarget;
    IScreenContext? lastScreen;
    NMerchantInventory? leavingShop;
    Task? purchase;
    public void SetActive(bool active)
    {
        if(Active!=active) CheckpointRepair.TrackFullRun(active);
        Active = active;
        selectionPrompt = null;
        if (active) lastAction = Time.GetTicksMsec();
    }

    public void Reset()
    {
        SetActive(false);
        lastTarget = lastScreen = null;
        reviewedShop = null;
        leavingShop = null;
        purchase = null;
    }

    public bool Ready(ulong interval)
    {
        var screen = ActiveScreenContext.Instance.GetCurrentScreen();
        if (!ReferenceEquals(screen, lastScreen)) {
            lastTarget = null;
            lastScreen = screen;
        }
        if (purchase is { IsCompleted: true } task) {
            purchase = null;
            task.GetAwaiter().GetResult();
        }
        ulong now = Time.GetTicksMsec();
        var state = RunSession.State;
        IScreenContext? prompt = screen switch {
            NCardRewardSelectionScreen when state?.BaseRoom is not EventRoom && state?.CurrentRoom is not EventRoom &&
                !CombatManager.Instance.IsInProgress => screen,
            NDeckUpgradeSelectScreen forge when state?.CurrentRoom is RestSiteRoom &&
                !forge._upgradeSinglePreviewContainer.Visible && !forge._upgradeMultiPreviewContainer.Visible => screen,
            _ => null
        };
        if (!ReferenceEquals(prompt, selectionPrompt)) {
            selectionPrompt = prompt;
            selectionOpened = now;
        }
        ulong earliest = lastAction + interval;
        Pause = ReviewPause.None;
        if (prompt != null) {
            earliest = Math.Max(earliest, selectionOpened) + ReviewMilliseconds;
            if (now < earliest) Pause = ReviewPause.Cards;
        } else if (screen is NMerchantInventory { IsOpen: true, Inventory: not null } shop) {
            // Start the review with the merchandise visible. Returning from a purchase is still the same visit.
            if (!ReferenceEquals(shop, reviewedShop)) {
                reviewedShop = shop;
                shopReadyAt = Math.Max(earliest, now) + ReviewMilliseconds;
            }
            earliest = Math.Max(earliest, shopReadyAt);
            if (now < shopReadyAt) Pause = ReviewPause.Shop;
        }
        return now >= earliest &&
            !((SceneTree)Engine.GetMainLoop()).Paused && !NDevConsole.IsConsoleVisible &&
            NGame.Instance?.Transition?.InTransition != true && NMapScreen.Instance?.IsTraveling != true;
    }

    public void Record() => lastAction = Time.GetTicksMsec();
    static bool Enabled(NClickableControl? b) => b != null && b.IsVisibleInTree() && b.IsEnabled && !b.IsQueuedForDeletion();
    bool Submit(object target, Action action, bool repeat = false)
    {
        if (!repeat && ReferenceEquals(target, lastTarget)) return false;
        lastTarget = target;
        Record();
        action();
        return true;
    }
    bool Click(NClickableControl? button, bool repeat = false) =>
        Enabled(button) && Submit(button!,button!.ForceClick,repeat);
    public bool HasModal => NModalContainer.Instance?.OpenModal != null;

    // Between model decisions, advance only the current game's navigation controls.
    public bool Navigate()
    {
        var screen = ActiveScreenContext.Instance.GetCurrentScreen();
        if (HasModal) {
            if (NModalContainer.Instance!.OpenModal is NFtue tutorial)
                Click(Screens.Visible<NFtueConfirmButton>(tutorial).FirstOrDefault(Enabled));
            return true;
        }
        switch (screen) {
            // Pandora's Box and similar events show the completed changes in
            // a read-only capstone. Only acknowledge that specific result page.
            case NSimpleCardsViewScreen results when Active:
                return Click(results.GetNodeOrNull<NButton>("ConfirmButton"));
            case NMerchantRoom shop when !shop.Inventory.IsOpen:
                Click(ReferenceEquals(shop.Inventory, leavingShop) ? shop.ProceedButton : shop.MerchantButton);
                return true;
            case NFakeMerchant fake when !fake.Inventory.IsOpen:
                Click(ReferenceEquals(fake.Inventory, leavingShop) || !fake.MerchantButton.IsVisibleInTree()
                    ? fake._proceedButton : fake.MerchantButton);
                return true;
            case NMapRoom when NMapScreen.Instance is {IsOpen:false, IsTravelEnabled:true} map:
                Submit(map,()=>map.Open()); return true;
            case NChooseABundleSelectionScreen bundle when bundle._selectedBundle != null:
                Click(bundle._previewConfirmButton); return true;
            case NTreasureRoom treasure when Enabled(treasure._chestButton):
                Click(treasure._chestButton); return true;
            case NEventRoom ev when !Screens.Visible<NEventOptionButton>(ev).Any(b=>Enabled(b) && !b.Option.IsLocked):
                if (Click(ev.Layout?.GetNodeOrNull<NButton>("%DialogueHitbox"),true)) return true;
                return Click(Screens.Visible<NProceedButton>(ev).FirstOrDefault(Enabled));
        }
        return false;
    }

    public void Apply(Player me, Decision decision, int index, CombatPilot combat)
    {
        var screen = ActiveScreenContext.Instance.GetCurrentScreen();
        var c = decision.Choices[index];
        if (decision.Kind is DecisionKind.Combat or DecisionKind.CardSelect) {
            ulong before = combat.Actions;
            if (decision.Kind == DecisionKind.CardSelect) combat.Select(screen,decision,c);
            else {
                if (!combat.Active && !combat.Toggle(me)) return;
                combat.Apply(me,decision,index);
            }
            if (combat.Actions != before) Record();
            return;
        }
        if (screen is not Node root) return;
        if (c.A is PotionModel p && c.Kind is ActionKind.UsePotion or ActionKind.DiscardPotion) {
            if (p.IsQueued || !ReferenceEquals(p.Owner,me) || me.GetPotionSlotIndex(p)<0 || !me.CanUseOrRemovePotions) return;
            if (c.Kind == ActionKind.DiscardPotion)
                Submit(p,()=> RunManager.Instance.ActionQueueSynchronizer.RequestEnqueue(new DiscardPotionGameAction(me,(uint)me.GetPotionSlotIndex(p),false)));
            else Submit(p,()=>p.EnqueueManualUse(p.TargetType == TargetType.TargetedNoCreature ? null : me.Creature));
            return;
        }
        switch (c.Kind) {
            case ActionKind.MapMove when screen is NMapScreen map && c.A is MapPoint point:
                if (map._mapPointDictionary.TryGetValue(point.coord,out var node) && Enabled(node) &&
                    ReferenceEquals(node.Point,point) && node.State == MapPointState.Travelable)
                    Submit(node,()=>map.OnMapPointSelectedLocally(node));
                break;
            case ActionKind.EventOption:
                Click(Screens.Visible<NEventOptionButton>(root).FirstOrDefault(b=>ReferenceEquals(b.Option,c.A))); break;
            case ActionKind.RestOption:
                Click(Screens.Visible<NRestSiteButton>(root).FirstOrDefault(b=>ReferenceEquals(b.Option,c.A))); break;
            case ActionKind.TakeReward:
                Click(Screens.Visible<NRewardButton>(root).FirstOrDefault(b=>ReferenceEquals(b.Reward,c.A))); break;
            case ActionKind.PickCardReward when c.A is CardModel card:
                var holder=Screens.Visible<NCardHolder>(root).FirstOrDefault(h=>ReferenceEquals(h.CardModel,card) && Enabled(h.Hitbox));
                if (holder!=null) Submit(holder,()=>holder.EmitSignal(NCardHolder.SignalName.Pressed,holder));
                break;
            case ActionKind.CardRewardAlt when screen is NCardRewardSelectionScreen reward:
                int alt=reward._extraOptions.ToList().FindIndex(a=>Vocab.Alt(a.OptionId)==c.Key);
                if (alt < 0) break;
                Click(Screens.Visible<NCardRewardAlternativeButton>(reward).ElementAtOrDefault(alt));
                break;
            case ActionKind.PickBundle:
                Click(Screens.Visible<NCardBundle>(root).FirstOrDefault(b=>ReferenceEquals(b.Bundle.FirstOrDefault(),c.A))?.Hitbox); break;
            case ActionKind.PickRelic:
                if (screen is NChooseARelicSelection)
                    Click(Screens.Visible<NRelicBasicHolder>(root).FirstOrDefault(h=>ReferenceEquals(h.Relic.Model,c.A)));
                else Click(Screens.Visible<NTreasureRoomRelicHolder>(root).FirstOrDefault(h=>Screens.TreasureRelicReady(h) && ReferenceEquals(h.Relic.Model,c.A)));
                break;
            case ActionKind.Leave when screen is NMerchantInventory inventory:
                if (purchase==null && Enabled(inventory._backButton)) {
                    if (Click(inventory._backButton)) leavingShop = inventory;
                }
                break;
            case ActionKind.Buy when screen is NMerchantInventory merchant && purchase==null:
                var slot=merchant.GetAllSlots().FirstOrDefault(s=>s.Entry is { IsStocked:true, EnoughGold:true } e &&
                    ReferenceEquals(e switch { MerchantCardEntry ce=>(object?)ce.CreationResult?.Card, MerchantRelicEntry re=>re.Model,
                        MerchantPotionEntry pe=>pe.Model, _=>e },c.A));
                if (slot!=null && Enabled(slot.Hitbox)) Submit(c.A!,()=>purchase=slot.OnSelected());
                break;
            case ActionKind.Leave when screen is NChooseABundleSelectionScreen:
                Click(Screens.Visible<NChoiceSelectionSkipButton>(root).FirstOrDefault(Enabled)); break;
            case ActionKind.SkipRelic when screen is NChooseARelicSelection relic:
                Click(relic._skipButton); break;
            case ActionKind.Leave or ActionKind.SkipRelic:
                Click(Screens.Visible<NProceedButton>(root).FirstOrDefault(Enabled)); break;
            case ActionKind.OpenChest when screen is NTreasureRoom treasure:
                Click(treasure._chestButton); break;
            case ActionKind.MinigameCell when screen is NCrystalSphereScreen sphere && decision.Sphere is {} board:
                bool big=c.F2!=0;
                if ((board.CrystalSphereTool==CrystalSphereMinigame.CrystalSphereToolType.Big)!=big)
                    Click(big?sphere._bigDivinationButton:sphere._smallDivinationButton);
                else Click(Screens.Visible<NCrystalSphereCell>(sphere).FirstOrDefault(cell=>cell.Entity.X==(int)c.F0 &&
                    cell.Entity.Y==(int)c.F1 && cell.Entity.IsHidden));
                break;
        }
    }
}
