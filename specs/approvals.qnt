// -*- mode: Bluespec; -*-
// SPDX-License-Identifier: GPL-3.0-or-later
//
// The follow -> plan -> grab -> approve flow and its safety rails (ADR 0005 §5.1, §5.2;
// docs/DESIGN.md §4.2.9), as a state machine. Code it stands for:
//
//   mode               config.Config.EffectiveMode (dry_run, approve, auto); PUT /api/mode (admin)
//   token scopes       store.Scope / scopeRank (read < act < admin; anything else ranks -1)
//   plan               web.planDownload -> manual.Grabber.Plan (POST /api/series/{id}/plan,
//                      MCP plan_download); the preview keeps owner, mode and GrabAction ("would")
//   grab               web.grabPreview -> manual.Grabber.GrabPreview (Previews.take, the mode
//                      check) -> manual.GrabWith (mode check again) -> dispatch.Grab / GrabQueued
//   grabDirect         POST /api/series/{id}/grab -> manual.GrabWith without a preview
//   runPlan            orchestrator run -> dispatch.Dispatch (enqueue as "run" in approve)
//   approve / reject   approval.Service.Approve / Reject (checkSelf, store DecideApproval,
//                      ReopenApproval when the client fails)
//   expire             store.ExpireApprovals
//
// Each action is atomic over one read of the config, as GrabWith and Approve are.
//
// Run: make spec (quint run with the invariant `safety`). The `witness*` definitions are
// expected to be violated: the trace shows the state is reachable, so `safety` is not
// passing vacuously.
module approvals {
  // ---- actors and scopes ----

  type Mode = DryRun | Approve | Auto
  type Status = Pending | Approved | Rejected | Expired

  pure val USER = "user" // a person: UI session or proxy header (admin, its choice is the approval)
  pure val LINK = "link" // a signed approve/reject link from a notification
  pure val RUN = "run"   // the orchestrator's scheduled or requested check
  pure val TOKENS = Set("token:a", "token:b", "token:r")
  // Scope rank of each token: read 0, act 1, admin 2.
  pure val SCOPE = Map("token:a" -> 1, "token:b" -> 2, "token:r" -> 0)
  pure val ACT = 1
  pure val ADMIN = 2

  pure val RELEASES = Set("r1", "r2")
  pure val MAX_ID = 5 // bounds previews and approvals together

  pure def isToken(a: str): bool = TOKENS.contains(a)
  // Fails closed: an actor without a known scope ranks -1.
  pure def scopeOf(a: str): int = if (a == USER) ADMIN else if (SCOPE.keys().contains(a)) SCOPE.get(a) else -1
  pure def mayAct(a: str): bool = scopeOf(a) >= ACT

  // What a grab by actor does in mode m (manual.GrabAction): "nothing", "queue" or "add".
  pure def grabAction(m: Mode, actor: str): str =
    if (m == DryRun) "nothing" else if (m == Approve and isToken(actor)) "queue" else "add"

  // ---- state ----

  // would: what the preview said the grab does.
  type Preview = { owner: str, release: str, mode: Mode, would: str, used: bool }
  type Approval = { release: str, createdBy: str, status: Status, decidedBy: str }
  // An add to the download client. actor: who chose it (the grabber, the run, or the decider
  // of the approval); approvalId -1 for a direct add.
  type Add = { release: str, mode: Mode, actor: str, approvalId: int, approvalCreator: str }
  // A grab of a preview. did: "nothing", "queue", "add", or "refused" (the mode changed since
  // the preview; the preview is used up and nothing happens).
  type Grab = { actor: str, pid: int, mode: Mode, did: str }
  // outcome: "approved", "rejected", or "failed" (the client refused; the pick waits again).
  type Decision = { id: int, by: str, outcome: str }

  var mode: Mode
  var previews: int -> Preview
  var approvals: int -> Approval
  var adds: List[Add]
  var grabs: List[Grab]
  var decisions: List[Decision]
  var nextId: int

  // A pick waits in the queue already: same release (the code also matches series and
  // overlapping episodes; one series here, so a release stands for its episodes).
  def pendingFor(r: str): bool =
    approvals.keys().exists(id => approvals.get(id).status == Pending and approvals.get(id).release == r)

  // ---- actions ----

  action init = all {
    mode' = DryRun, // the config default
    previews' = Map(),
    approvals' = Map(),
    adds' = List(),
    grabs' = List(),
    decisions' = List(),
    nextId' = 0,
  }

  // Switching the mode needs admin (ADR 0005 §5.1).
  action setMode(actor: str, m: Mode): bool = all {
    scopeOf(actor) >= ADMIN,
    mode' = m,
    previews' = previews,
    approvals' = approvals,
    adds' = adds,
    grabs' = grabs,
    decisions' = decisions,
    nextId' = nextId,
  }

  // Step one: a preview bound to the actor and the mode. Nothing is added.
  action plan(actor: str, r: str): bool = all {
    mayAct(actor),
    nextId < MAX_ID,
    previews' = previews.put(nextId, { owner: actor, release: r, mode: mode, would: grabAction(mode, actor), used: false }),
    nextId' = nextId + 1,
    mode' = mode,
    approvals' = approvals,
    adds' = adds,
    grabs' = grabs,
    decisions' = decisions,
  }

  // The effect of a grab of release r by actor in the current mode: a token's grab is queued
  // in approve; a person's is added (its choice is the approval); dry run adds nothing; auto
  // adds. pid: the preview, -1 for a grab without one.
  action grabEffect(actor: str, r: str, pid: int): bool = {
    val did = grabAction(mode, actor)
    val insert = did == "queue" and not(pendingFor(r))
    all {
      not(insert) or nextId < MAX_ID,
      approvals' = if (insert) approvals.put(nextId, { release: r, createdBy: actor, status: Pending, decidedBy: "" })
                   else approvals,
      nextId' = if (insert) nextId + 1 else nextId,
      adds' = if (did == "add") adds.append({ release: r, mode: mode, actor: actor, approvalId: -1, approvalCreator: "" })
              else adds,
      grabs' = if (pid >= 0) grabs.append({ actor: actor, pid: pid, mode: mode, did: did }) else grabs,
    }
  }

  // Step two: carry out the preview once. Previews.take returns only the owner's preview and
  // removes it; when the mode changed since the preview, the grab is refused and the
  // preview is used up.
  action doGrab(actor: str, pid: int, p: Preview): bool = all {
    mayAct(actor),
    p.owner == actor,
    not(p.used),
    previews' = previews.set(pid, { ...p, used: true }),
    mode' = mode,
    decisions' = decisions,
    if (p.mode == mode) grabEffect(actor, p.release, pid)
    else all {
      grabs' = grabs.append({ actor: actor, pid: pid, mode: mode, did: "refused" }),
      approvals' = approvals,
      adds' = adds,
      nextId' = nextId,
    },
  }

  action grab(actor: str, pid: int): bool = all {
    previews.keys().contains(pid),
    doGrab(actor, pid, previews.get(pid)),
  }

  // The one-step grab with an info hash (POST /api/series/{id}/grab): no preview, the same
  // rules for the add.
  action grabDirect(actor: str, r: str): bool = all {
    mayAct(actor),
    grabEffect(actor, r, -1),
    mode' = mode,
    previews' = previews,
    decisions' = decisions,
  }

  // A run: in approve its pick is queued as "run", in auto it is added, in dry run recorded only.
  action runPlan(r: str): bool = {
    val insert = mode == Approve and not(pendingFor(r))
    all {
      not(insert) or nextId < MAX_ID,
      approvals' = if (insert) approvals.put(nextId, { release: r, createdBy: RUN, status: Pending, decidedBy: "" })
                   else approvals,
      nextId' = if (insert) nextId + 1 else nextId,
      adds' = if (mode == Auto) adds.append({ release: r, mode: mode, actor: RUN, approvalId: -1, approvalCreator: "" })
              else adds,
      mode' = mode,
      previews' = previews,
      grabs' = grabs,
      decisions' = decisions,
    }
  }

  // Who may decide: a person, a signed link, or a token with act that did not queue the pick.
  pure def mayDecide(actor: str, a: Approval): bool =
    (actor == LINK or mayAct(actor)) and not(isToken(actor) and a.createdBy == actor)

  // Approve: refused in dry run; the compare-and-set needs a pending pick. clientOk false: the
  // client failed, nothing is added and the pick is pending again (ReopenApproval).
  action doApprove(actor: str, id: int, a: Approval, clientOk: bool): bool = all {
    mayDecide(actor, a),
    mode != DryRun,
    a.status == Pending,
    approvals' = if (clientOk) approvals.set(id, { ...a, status: Approved, decidedBy: actor }) else approvals,
    adds' = if (clientOk) adds.append({ release: a.release, mode: mode, actor: actor, approvalId: id, approvalCreator: a.createdBy })
            else adds,
    decisions' = decisions.append({ id: id, by: actor, outcome: if (clientOk) "approved" else "failed" }),
    mode' = mode,
    previews' = previews,
    grabs' = grabs,
    nextId' = nextId,
  }

  action approve(actor: str, id: int, clientOk: bool): bool = all {
    approvals.keys().contains(id),
    doApprove(actor, id, approvals.get(id), clientOk),
  }

  action doReject(actor: str, id: int, a: Approval): bool = all {
    mayDecide(actor, a),
    a.status == Pending,
    approvals' = approvals.set(id, { ...a, status: Rejected, decidedBy: actor }),
    decisions' = decisions.append({ id: id, by: actor, outcome: "rejected" }),
    mode' = mode,
    previews' = previews,
    adds' = adds,
    grabs' = grabs,
    nextId' = nextId,
  }

  action reject(actor: str, id: int): bool = all {
    approvals.keys().contains(id),
    doReject(actor, id, approvals.get(id)),
  }

  action expire(id: int): bool = all {
    approvals.keys().contains(id),
    approvals.get(id).status == Pending,
    approvals' = approvals.set(id, { ...approvals.get(id), status: Expired, decidedBy: "expiry" }),
    mode' = mode,
    previews' = previews,
    adds' = adds,
    grabs' = grabs,
    decisions' = decisions,
    nextId' = nextId,
  }

  // Any actor tries anything; the guards decide what happens. Read tokens, unknown actors and
  // the empty actor are included so the scope rails are exercised.
  pure val ACTORS = TOKENS.union(Set(USER, LINK, "token:gone", ""))

  action step = {
    nondet actor = ACTORS.oneOf()
    nondet r = RELEASES.oneOf()
    nondet id = 0.to(MAX_ID - 1).oneOf()
    nondet m = Set(DryRun, Approve, Auto).oneOf()
    nondet clientOk = Set(true, false).oneOf()
    any {
      setMode(actor, m),
      plan(actor, r),
      grab(actor, id),
      grabDirect(actor, r),
      runPlan(r),
      approve(actor, id, clientOk),
      reject(actor, id),
      expire(id),
    }
  }

  // ---- invariants: the security rules ----

  // No token approves or rejects a pick it queued itself (ADR 0005 §5.1).
  val noSelfDecision = decisions.indices().forall(i =>
    not(isToken(decisions[i].by) and approvals.get(decisions[i].id).createdBy == decisions[i].by))

  // Deciders are a person, a signed link, or a token with act; never read or unknown.
  val decidersMayAct = decisions.indices().forall(i => decisions[i].by == LINK or mayAct(decisions[i].by))

  // Dry run never contacts the client.
  val dryRunAddsNothing = adds.indices().forall(i => adds[i].mode != DryRun)

  // Approve mode is never bypassed: in approve a token's choice reaches the client only
  // through an approval.
  val approveModeNotBypassed = adds.indices().forall(i =>
    (adds[i].mode == Approve and isToken(adds[i].actor)) implies adds[i].approvalId >= 0)

  // In approve, a run's pick reaches the client only through an approval.
  val runPicksQueuedInApprove = adds.indices().forall(i =>
    (adds[i].mode == Approve and adds[i].actor == RUN) implies adds[i].approvalId >= 0)

  // An add through an approval was not chosen by the token that queued it.
  val noOwnPickAdded = adds.indices().forall(i =>
    adds[i].approvalId >= 0 implies not(isToken(adds[i].actor) and adds[i].actor == adds[i].approvalCreator))

  // Every add was chosen by someone allowed to: the run, a link, a person or an act token.
  val addsAuthorised = adds.indices().forall(i => adds[i].actor == RUN or adds[i].actor == LINK or mayAct(adds[i].actor))

  // Every queued pick was queued by the run or by an act token.
  val queuedByAllowed = approvals.keys().forall(id =>
    approvals.get(id).createdBy == RUN or (isToken(approvals.get(id).createdBy) and mayAct(approvals.get(id).createdBy)))

  // A pick is added at most once, and only once it is approved (never pending, rejected or expired).
  val approvalAddedOnce = adds.indices().forall(i => adds.indices().forall(j =>
    (i != j and adds[i].approvalId >= 0) implies adds[i].approvalId != adds[j].approvalId))
  val addedApprovalIsApproved = adds.indices().forall(i =>
    adds[i].approvalId >= 0 implies approvals.get(adds[i].approvalId).status == Approved)

  // A preview is used by its owner only, once, and in the mode it was made in (§5.2).
  val previewOwnerOnly = grabs.indices().forall(i => previews.get(grabs[i].pid).owner == grabs[i].actor)
  val previewUsedOnce = grabs.indices().forall(i => grabs.indices().forall(j =>
    i != j implies grabs[i].pid != grabs[j].pid))
  val grabInPreviewMode = grabs.indices().forall(i =>
    grabs[i].did != "refused" implies previews.get(grabs[i].pid).mode == grabs[i].mode)

  // The grab does what the preview said, or nothing (§5.2).
  val grabDoesWhatPreviewSaid = grabs.indices().forall(i =>
    grabs[i].did == "refused" or grabs[i].did == previews.get(grabs[i].pid).would)

  // A decided pick stays decided: approved and rejected carry who decided them.
  val decidedHasDecider = approvals.keys().forall(id =>
    approvals.get(id).status == Pending or approvals.get(id).decidedBy != "")

  val safety = and {
    noSelfDecision,
    decidersMayAct,
    dryRunAddsNothing,
    approveModeNotBypassed,
    runPicksQueuedInApprove,
    noOwnPickAdded,
    addsAuthorised,
    queuedByAllowed,
    approvalAddedOnce,
    addedApprovalIsApproved,
    previewOwnerOnly,
    previewUsedOnce,
    grabInPreviewMode,
    grabDoesWhatPreviewSaid,
    decidedHasDecider,
  }

  // ---- witnesses: expected to be violated (the trace shows the case is reachable) ----

  // A token approves a pick another token queued.
  val witnessOtherTokenApproves = not(adds.indices().exists(i =>
    isToken(adds[i].actor) and isToken(adds[i].approvalCreator) and adds[i].actor != adds[i].approvalCreator))
  // A token approves a pick a run queued.
  val witnessTokenApprovesRunPick = not(adds.indices().exists(i =>
    isToken(adds[i].actor) and adds[i].approvalCreator == RUN))
  // A failed approval puts the pick back and a later approval adds it.
  val witnessRetryAfterFailure = not(adds.indices().exists(i =>
    adds[i].approvalId >= 0 and decisions.indices().exists(j =>
      decisions[j].id == adds[i].approvalId and decisions[j].outcome == "failed")))
  // An admin switches the mode between plan and grab, and the grab is refused.
  val witnessModeChangeRefused = not(grabs.indices().exists(i => grabs[i].did == "refused"))
  // A token's preview queues in approve.
  val witnessPreviewQueues = not(grabs.indices().exists(i => grabs[i].did == "queue"))
}
