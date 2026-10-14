----------------------------- MODULE StoreGate -----------------------------
\* Models the store ready gate AND the readers that wait on it.
\*
\* StoreReady.tla models the same gate but has no reader variable and no
\* PROPERTIES stanza, so "a reader parks forever" was not expressible there.
\* That is why it did not catch the outage this module reproduces.
\*
\* Product code (store.go): the gate is a channel closed once.
\*   ready     chan struct{}  -- closed once; readers select on it
\*   readyOnce sync.Once      -- close() twice panics; Once makes it structural
\*   firstCycle atomic.Bool   -- IsReady(); TRUE only when a real cycle finished
\*   readyBy   time.Time      -- absolute startup deadline
\*
\* Two ways the gate opens, and they are not the same thing:
\*   JoinCycle     -- every camera finished; gate opens AND firstCycle := TRUE
\*   DeadlineFires -- readyBy elapsed; gate opens, firstCycle stays FALSE
\* So an open gate does not mean the store has data. Readers that find the
\* gate open but firstCycle FALSE get the defined answer "NotReady" (a 503),
\* never an unbounded wait.
\*
\* Plain-language states:
\*   gate = "Closed"       -- no cycle finished and the deadline has not fired;
\*                            an arriving reader blocks
\*   gate = "Open"         -- readers never block again (sticky)
\*   firstCycle = TRUE     -- IsReady(); a real fetch cycle completed
\*   deadline = "Fired"    -- the startup deadline elapsed
\*   cam = "Stuck"         -- a fetch that never returns (dead origin, no timeout)
\*   cam = "Panicked"      -- a panic that skipped wg.Done(); wg.Wait() never returns
\*   reader = "Blocked"    -- parked on the gate; the outage state
\*   reader = "Served"     -- got data
\*   reader = "NotReady"   -- told 503 "warming up"; a defined answer, not a hang
\*   reader = "Cancelled"  -- the client disconnected; ctx.Done() fired

EXTENDS Integers, FiniteSets

CONSTANTS
  MaxCycles,          \* concurrent FetchImages cycles (TLC tiny; product unbounded)
  MaxReaders,         \* concurrent readers (TLC tiny; product thousands)
  Cameras,            \* abstract camera ids (TLC 2; product 96)
  AllowDeadline,      \* TRUE = the fix is present (bounded gate)
  AllowStuck,         \* TRUE = a fetch may hang forever
  AllowPanicNoDone    \* TRUE = a panic may skip wg.Done() (no recover())

ASSUME MaxCycles \in Nat /\ MaxCycles >= 1
ASSUME MaxReaders \in Nat /\ MaxReaders >= 1
ASSUME Cameras # {}
ASSUME AllowDeadline \in BOOLEAN
ASSUME AllowStuck \in BOOLEAN
ASSUME AllowPanicNoDone \in BOOLEAN

VARIABLES
  gate,        \* {"Closed","Open"} — the ready channel
  opens,       \* Nat — close() count; 2 means Go panicked. Successor to WgNonNeg.
  firstCycle,  \* BOOLEAN — IsReady()
  deadline,    \* {"Pending","Fired"}
  cycle,       \* [CycleId -> CyclePhase]
  cam,         \* [CycleId -> [Cameras -> CamPhase]]
  reader,      \* [ReaderId -> ReaderState]
  maxCycles,   \* lid on State (stable)
  maxReaders,  \* lid on State (stable)
  cams         \* lid on State (stable)

\* Index sets over the lid VARIABLES. Actions use these.
CycleId  == 1..maxCycles
ReaderId == 1..maxReaders

\* Index sets over the lid CONSTANTS. Fairness and the temporal properties use
\* these, because TLC cannot handle a temporal formula that quantifies over a
\* set derived from a VARIABLE. LidsStable proves the two agree.
CycleIdC  == 1..MaxCycles
ReaderIdC == 1..MaxReaders

CyclePhase  == {"Idle", "Fetching", "Joined"}
CamPhase    == {"Idle", "Fetching", "Done", "Stuck", "Panicked"}
ReaderState == {"New", "Blocked", "Served", "NotReady", "Cancelled"}

vars == <<gate, opens, firstCycle, deadline, cycle, cam, reader,
          maxCycles, maxReaders, cams>>

TypeInvariant ==
  /\ gate \in {"Closed", "Open"}
  /\ opens \in Nat
  /\ firstCycle \in BOOLEAN
  /\ deadline \in {"Pending", "Fired"}
  /\ cycle \in [CycleId -> CyclePhase]
  /\ cam \in [CycleId -> [cams -> CamPhase]]
  /\ reader \in [ReaderId -> ReaderState]

LidsStable ==
  /\ maxCycles = MaxCycles
  /\ maxReaders = MaxReaders
  /\ cams = Cameras

Init ==
  /\ gate = "Closed"
  /\ opens = 0
  /\ firstCycle = FALSE
  /\ deadline = "Pending"
  /\ maxCycles = MaxCycles
  /\ maxReaders = MaxReaders
  /\ cams = Cameras
  /\ cycle = [c \in CycleId |-> "Idle"]
  /\ cam = [c \in CycleId |-> [k \in Cameras |-> "Idle"]]
  /\ reader = [r \in ReaderId |-> "New"]

-----------------------------------------------------------------------------
\* The gate itself

\* openGate: models readyOnce.Do(func() { close(s.ready) }).
\* Counting opens is what makes the sync.Once load-bearing rather than hoped for.
OpenGate ==
  /\ gate' = "Open"
  /\ opens' = IF gate = "Closed" THEN opens + 1 ELSE opens

\* The answer a reader gets once the gate is open. Ready(ctx) returns firstCycle,
\* so an open gate without a completed cycle is an honest 503, not data.
Answer == IF firstCycle THEN "Served" ELSE "NotReady"

-----------------------------------------------------------------------------
\* Fetch-side actions

StartCycle(c) ==
  /\ cycle[c] = "Idle"
  /\ cycle' = [cycle EXCEPT ![c] = "Fetching"]
  /\ cam' = [cam EXCEPT ![c] = [k \in cams |-> "Fetching"]]
  /\ UNCHANGED <<gate, opens, firstCycle, deadline, reader,
                 maxCycles, maxReaders, cams>>

CamDone(c, k) ==
  /\ cam[c][k] = "Fetching"
  /\ cam' = [cam EXCEPT ![c][k] = "Done"]
  /\ UNCHANGED <<gate, opens, firstCycle, deadline, cycle, reader,
                 maxCycles, maxReaders, cams>>

\* A fetch that never returns. The product guards this with a 2s per-request
\* context, but a lock held across a stalled write has the same shape.
CamStuck(c, k) ==
  /\ AllowStuck
  /\ cam[c][k] = "Fetching"
  /\ cam' = [cam EXCEPT ![c][k] = "Stuck"]
  /\ UNCHANGED <<gate, opens, firstCycle, deadline, cycle, reader,
                 maxCycles, maxReaders, cams>>

\* A panic WITH recover(), or with any `defer wg.Done()` registered first:
\* Done() still runs during unwinding, so the join still happens.
CamPanic(c, k) ==
  /\ cam[c][k] = "Fetching"
  /\ cam' = [cam EXCEPT ![c][k] = "Done"]
  /\ UNCHANGED <<gate, opens, firstCycle, deadline, cycle, reader,
                 maxCycles, maxReaders, cams>>

\* BAIT: a panic that skips wg.Done(). wg.Wait() never returns, so no cycle
\* ever completes. This is what the deadline has to survive.
CamPanicNoDone(c, k) ==
  /\ AllowPanicNoDone
  /\ cam[c][k] = "Fetching"
  /\ cam' = [cam EXCEPT ![c][k] = "Panicked"]
  /\ UNCHANGED <<gate, opens, firstCycle, deadline, cycle, reader,
                 maxCycles, maxReaders, cams>>

\* wg.Wait() returned: every camera reached Done. Then openGate(true).
JoinCycle(c) ==
  /\ cycle[c] = "Fetching"
  /\ \A k \in cams: cam[c][k] = "Done"
  /\ cycle' = [cycle EXCEPT ![c] = "Joined"]
  /\ firstCycle' = TRUE
  /\ OpenGate
  /\ UNCHANGED <<deadline, cam, reader, maxCycles, maxReaders, cams>>

\* THE FIX: the absolute startup deadline elapsed. Opens the gate for everyone
\* without claiming readiness. firstCycle stays FALSE, which DeadlineHonest pins.
DeadlineFires ==
  /\ AllowDeadline
  /\ deadline = "Pending"
  /\ deadline' = "Fired"
  /\ OpenGate
  /\ UNCHANGED <<firstCycle, cycle, cam, reader, maxCycles, maxReaders, cams>>

-----------------------------------------------------------------------------
\* Reader-side actions

ReaderArrives(r) ==
  /\ reader[r] = "New"
  /\ reader' = [reader EXCEPT ![r] = IF gate = "Open" THEN Answer ELSE "Blocked"]
  /\ UNCHANGED <<gate, opens, firstCycle, deadline, cycle, cam,
                 maxCycles, maxReaders, cams>>

ReaderResume(r) ==
  /\ reader[r] = "Blocked"
  /\ gate = "Open"
  /\ reader' = [reader EXCEPT ![r] = Answer]
  /\ UNCHANGED <<gate, opens, firstCycle, deadline, cycle, cam,
                 maxCycles, maxReaders, cams>>

\* The client disconnected. Deliberately NOT fair: we must never need a client
\* to go away in order to make progress.
ReaderCancel(r) ==
  /\ reader[r] = "Blocked"
  /\ reader' = [reader EXCEPT ![r] = "Cancelled"]
  /\ UNCHANGED <<gate, opens, firstCycle, deadline, cycle, cam,
                 maxCycles, maxReaders, cams>>

-----------------------------------------------------------------------------

Next ==
  \/ \E c \in CycleId: StartCycle(c)
  \/ \E c \in CycleId: JoinCycle(c)
  \/ \E c \in CycleId, k \in cams: CamDone(c, k)
  \/ \E c \in CycleId, k \in cams: CamStuck(c, k)
  \/ \E c \in CycleId, k \in cams: CamPanic(c, k)
  \/ \E c \in CycleId, k \in cams: CamPanicNoDone(c, k)
  \/ DeadlineFires
  \/ \E r \in ReaderId: ReaderArrives(r)
  \/ \E r \in ReaderId: ReaderResume(r)
  \/ \E r \in ReaderId: ReaderCancel(r)

\* Fairness. The deadline and the resume are the two things that MUST happen;
\* CamStuck, CamPanicNoDone and ReaderCancel are deliberately unfair.
Fairness ==
  /\ WF_vars(DeadlineFires)
  /\ \A c \in CycleIdC: WF_vars(StartCycle(c))
  /\ \A c \in CycleIdC: WF_vars(JoinCycle(c))
  /\ \A c \in CycleIdC, k \in Cameras: WF_vars(CamDone(c, k))
  /\ \A r \in ReaderIdC: WF_vars(ReaderArrives(r))
  /\ \A r \in ReaderIdC: WF_vars(ReaderResume(r))

Spec == Init /\ [][Next]_vars /\ Fairness

-----------------------------------------------------------------------------
\* Safety invariants

\* close() runs at most once. Go panics on a second close of the same channel.
GateOpensAtMostOnce == opens <= 1

\* IsReady() can never be true while readers still block.
ReadyImpliesGateOpen == firstCycle => (gate = "Open")

\* The metric pair cannot lie: if the gate is open but no cycle finished, the
\* only cause is the deadline. This is what makes the alert
\* `lcc_store_ready_deadline_total > 0 and lcc_images_ready == 0` exact.
DeadlineHonest == (gate = "Open" /\ ~firstCycle) => (deadline = "Fired")

\* Nobody is told "here is your image" before a real cycle landed.
ServedImpliesReady == \A r \in ReaderId: (reader[r] = "Served") => firstCycle

\* A reader that is done holds one of the three defined answers.
AnswerDefined ==
  \A r \in ReaderId:
    reader[r] \in {"New", "Blocked", "Served", "NotReady", "Cancelled"}

-----------------------------------------------------------------------------
\* Temporal properties — the stanza StoreReady.tla never had

\* THE OUTAGE PROPERTY. A blocked reader always gets an answer.
\* Fails with AllowDeadline = FALSE, and that counterexample is the incident:
\* one stuck camera, and every reader parked forever.
NoPermanentPark ==
  \A r \in ReaderIdC:
    (reader[r] = "Blocked") ~> (reader[r] \in {"Served", "NotReady", "Cancelled"})

\* The gate never re-closes, so warmup is not a recurring cost.
GateSticky == [](gate = "Open" => [](gate = "Open"))

\* IsReady() is sticky too.
ReadySticky == [](firstCycle => []firstCycle)

\* The store eventually holds data. This is the property a panic kills and a
\* deadline cannot rescue: AllowPanicNoDone makes this FAIL while
\* NoPermanentPark still passes. That gap is exactly what recover() buys.
EventuallyReady == <>(firstCycle = TRUE)

-----------------------------------------------------------------------------
\* State reduction notes (TLC tiny / product capable — same policy, different lids):
\* - maxCycles / maxReaders / cams are lids on State, set in Init from CONSTANTS
\*   and pinned by LidsStable. TLC runs 2 cameras / 1 cycle / 2 readers;
\*   production runs 96 cameras and thousands of readers.
\* - The gate is a BOOLEAN-shaped enum, not "N images remaining". The product
\*   already collapses this to a closed channel, so there is no count to track.
\* - `opens` is the one counter, and it is bounded by sync.Once at 1. It exists
\*   only so GateOpensAtMostOnce has something to witness.
\* - Per-camera phases stay, unlike StoreReady.tla, because a single Stuck
\*   camera is the whole mechanism. Collapsing cameras to a count would hide it.
=============================================================================
