/-
  Formal model of the safety decision procedure implemented by
  `pkg/diff.computeVerdict` and mirrored by wrapper reporting.

  The Go implementation classifies a module bump from three inputs: a downgrade
  flag, the number of breaking findings, and the number of warnings. This file
  proves the invariants that CI relies on:

    * safety is exactly "not a downgrade and no breaking findings";
    * the verdict partition (DOWNGRADE / BREAKING_CHANGES / WARNINGS_ONLY / SAFE)
      agrees with that safety decision;
    * introducing a breaking finding cannot leave a module marked safe;
    * a downgrade always recommends the old pin, with explicit empty-version fallbacks;
    * a true removal (no new address) never suppresses itself, duplicate shifts are
      idempotent, and a suppressed resource is never emitted again;
    * wrapper totals that fold in upstream findings preserve the INV-3 equivalence
      `total_breaking = 0 <=> can_safely_update` when upstream is not a downgrade.

  These are proofs about the abstract decision procedure, not a proof that the
  Go parser or the repository's fidelity tests are correct. See
  `docs/formalproof.md` for scope and verification instructions.
-/
namespace TerraformAstFormal

inductive BumpType where
  | identical
  | patch
  | minor
  | major
  | downgrade
  | invalid
  deriving DecidableEq, Repr

inductive Verdict where
  | downgrade
  | breakingChanges
  | warningsOnly
  | safe
  deriving DecidableEq, Repr

structure DiffSummary where
  oldVersion : String
  newVersion : String
  bump : BumpType
  isDowngrade : Bool
  totalBreaking : Nat
  totalWarnings : Nat
  totalNewFeatures : Nat

/-- Mirrors `CanSafelyUpdate` in `computeVerdict`: warnings never block an update. -/
def canSafelyUpdate (s : DiffSummary) : Bool :=
  !(s.isDowngrade || s.totalBreaking > 0)

/-- Mirrors the ordered branches of `computeVerdict`. -/
def verdict (s : DiffSummary) : Verdict :=
  if s.isDowngrade then Verdict.downgrade
  else if s.totalBreaking > 0 then Verdict.breakingChanges
  else if s.totalWarnings > 0 then Verdict.warningsOnly
  else Verdict.safe

/-- Adding `k` breaking findings models a stricter diff of the same version pair. -/
def addBreaking (s : DiffSummary) (k : Nat) : DiffSummary :=
  { s with totalBreaking := s.totalBreaking + k }

/-- Mirrors the source of the recommended pin in `recommendSafePin`.
    An empty version string is represented by `""`, as in the Go report. -/
def safePin (s : DiffSummary) : String :=
  if s.isDowngrade then s.oldVersion
  else if canSafelyUpdate s && s.newVersion != "" then s.newVersion
  else if s.totalBreaking > 0 && s.oldVersion != "" then s.oldVersion
  else ""

theorem safe_iff_no_downgrade_no_breaking (s : DiffSummary) :
    canSafelyUpdate s = true ↔ s.isDowngrade = false ∧ s.totalBreaking = 0 := by
  unfold canSafelyUpdate
  cases s.isDowngrade <;> cases s.totalBreaking <;> simp

theorem verdict_eq_downgrade_iff (s : DiffSummary) :
    verdict s = Verdict.downgrade ↔ s.isDowngrade = true := by
  unfold verdict
  cases s.isDowngrade <;> cases s.totalBreaking <;> cases s.totalWarnings <;> simp

theorem verdict_eq_breaking_iff (s : DiffSummary) :
    verdict s = Verdict.breakingChanges ↔ s.isDowngrade = false ∧ s.totalBreaking > 0 := by
  unfold verdict
  cases s.isDowngrade <;> cases s.totalBreaking <;> cases s.totalWarnings <;> simp

theorem verdict_safe_iff_can_safely_update (s : DiffSummary) :
    verdict s = Verdict.safe ∨ verdict s = Verdict.warningsOnly ↔ canSafelyUpdate s = true := by
  rw [safe_iff_no_downgrade_no_breaking]
  unfold verdict
  cases s.isDowngrade <;> cases s.totalBreaking <;> cases s.totalWarnings <;> simp

theorem downgrade_keeps_old_pin (s : DiffSummary) (h : s.isDowngrade = true) :
    safePin s = s.oldVersion := by
  simp [safePin, h]

theorem added_breaking_is_unsafe (s : DiffSummary) (hDown : s.isDowngrade = false)
    (k : Nat) (hk : k > 0) :
    canSafelyUpdate (addBreaking s k) = false ∧
      verdict (addBreaking s k) = Verdict.breakingChanges := by
  have hPos : s.totalBreaking + k > 0 := by
    cases k with
    | zero => cases hk
    | succ k' => exact Nat.succ_pos (s.totalBreaking + k')
  constructor
  · unfold canSafelyUpdate addBreaking
    simp [hDown, hPos]
  · unfold verdict addBreaking
    simp [hDown, hPos]

/-! ## Pin fallbacks for empty version strings -/

theorem downgrade_without_old_version_has_no_pin (s : DiffSummary)
    (hDown : s.isDowngrade = true) (hOldEmpty : s.oldVersion = "") :
    safePin s = "" := by
  simp [safePin, hDown, hOldEmpty]

theorem breaking_without_new_version_uses_old_pin (s : DiffSummary)
    (hDown : s.isDowngrade = false) (hNewEmpty : s.newVersion = "")
    (hBreak : s.totalBreaking > 0) (hOld : s.oldVersion != "") :
    safePin s = s.oldVersion := by
  unfold safePin
  simp [hDown, hNewEmpty, hBreak, hOld, canSafelyUpdate]

theorem safe_without_new_version_has_no_pin (s : DiffSummary)
    (hDown : s.isDowngrade = false) (hBreak : s.totalBreaking = 0)
    (hNewEmpty : s.newVersion = "") :
    safePin s = "" := by
  unfold safePin
  simp [hDown, hBreak, hNewEmpty, canSafelyUpdate]

/-! ## Address-shift suppression -/

structure AddressShift where
  oldAddress : String
  newAddress : String
  isRecreation : Bool

/-- Mirrors the `shiftedOld` set built in `compareResources`: only a shift with a
    non-empty destination suppresses a finding at the original address. -/
def shiftedOld (shifts : List AddressShift) (addr : String) : Bool :=
  shifts.any (fun sh => sh.newAddress != "" && sh.oldAddress == addr)

/-- Old-address findings that survive suppression. -/
def emittedOldFindings (shifts : List AddressShift) (resources : List String) : List String :=
  resources.filter (fun addr => !shiftedOld shifts addr)

theorem true_removal_does_not_suppress (shifts : List AddressShift) (addr : String) :
    shiftedOld ({ oldAddress := addr, newAddress := "", isRecreation := true } :: shifts) addr =
      shiftedOld shifts addr := by
  simp [shiftedOld]

theorem duplicate_shifts_are_idempotent (shifts : List AddressShift) (addr : String) :
    shiftedOld (shifts ++ shifts) addr = shiftedOld shifts addr := by
  simp [shiftedOld]

theorem suppressed_resource_is_not_emitted (shifts : List AddressShift)
    (resources : List String) (addr : String) (h : shiftedOld shifts addr = true) :
    addr ∉ emittedOldFindings shifts resources := by
  simp [emittedOldFindings, h]

/-! ## Wrapper count equivalence (INV-3) -/

structure WrapperSummary where
  wrapperBreaking : Nat
  upstream : DiffSummary

/-- The wrapper verdict is unsafe when the wrapper itself has breaking issues or the
    folded upstream diff is unsafe, matching `AnalyzeWrapper` in `pkg/wrapper`. -/
def wrapperUnsafe (w : WrapperSummary) : Bool :=
  w.wrapperBreaking > 0 || !canSafelyUpdate w.upstream

/-- Upstream breaking counts are added to the wrapper total after verdict selection. -/
def wrapperTotalBreaking (w : WrapperSummary) : Nat :=
  w.wrapperBreaking + w.upstream.totalBreaking

theorem wrapper_total_breaking_zero_iff_safe (w : WrapperSummary)
    (hNoDowngrade : w.upstream.isDowngrade = false) :
    wrapperTotalBreaking w = 0 ↔ wrapperUnsafe w = false := by
  unfold wrapperUnsafe wrapperTotalBreaking canSafelyUpdate
  cases w.wrapperBreaking <;> cases w.upstream.totalBreaking <;> simp [hNoDowngrade]

/-! ## Upgrade-path contiguous safe-harbor planning (`pkg/planner.AnalyzeUpgradePath`) -/

structure PlanStep where
  fromVer : String
  toVer : String
  diff : DiffSummary

/-- Mirrors the sequential loop in `AnalyzeUpgradePath`: advances `recVer` while every
    prior step and the current step are safe; once any step fails, both `accSafe` and
    `recVer` freeze for all remaining steps. -/
def foldPlan : Bool → String → List PlanStep → Bool × String
  | accSafe, recVer, [] => (accSafe, recVer)
  | accSafe, recVer, s :: rest =>
      if canSafelyUpdate s.diff && accSafe then
        foldPlan true s.toVer rest
      else
        foldPlan false recVer rest

theorem plan_stopped_is_sticky (v : String) (steps : List PlanStep) :
    foldPlan false v steps = (false, v) := by
  induction steps with
  | nil => rfl
  | cons s rest ih =>
      simp [foldPlan, ih]

theorem plan_breaking_head_stops_at_start (start : String) (s : PlanStep) (rest : List PlanStep)
    (hUnsafe : canSafelyUpdate s.diff = false) :
    foldPlan true start (s :: rest) = (false, start) := by
  simp [foldPlan, hUnsafe, plan_stopped_is_sticky]

theorem plan_all_safe_iff (start : String) (steps : List PlanStep) :
    (foldPlan true start steps).1 = true ↔ steps.all (fun s => canSafelyUpdate s.diff) = true := by
  induction steps generalizing start with
  | nil => simp [foldPlan]
  | cons s rest ih =>
      cases h : canSafelyUpdate s.diff
      · simp [foldPlan, h, plan_stopped_is_sticky]
      · simp [foldPlan, h, ih]

theorem plan_all_safe_reaches_last (start : String) (s : PlanStep) (rest : List PlanStep)
    (hAll : (s :: rest).all (fun st => canSafelyUpdate st.diff) = true) :
    (foldPlan true start (s :: rest)).2 = ((s :: rest).getLast (List.cons_ne_nil s rest)).toVer := by
  induction rest generalizing start s with
  | nil =>
      simp only [List.all_cons, List.all_nil, Bool.and_true] at hAll
      simp [foldPlan, hAll]
  | cons s2 tail ih =>
      simp only [List.all_cons, Bool.and_eq_true] at hAll
      have hHead : canSafelyUpdate s.diff = true := hAll.1
      have hRest : (s2 :: tail).all (fun st => canSafelyUpdate st.diff) = true := by
        simp [List.all_cons, hAll.2]
      have hStep : foldPlan true start (s :: s2 :: tail) = foldPlan true s.toVer (s2 :: tail) := by
        simp [foldPlan, hHead]
      rw [hStep, List.getLast_cons (List.cons_ne_nil s2 tail)]
      exact ih s.toVer s2 hRest

/-! ## Semver constraint interval monotonicity (`pkg/semverutil.ParseConstraintRange`) -/

/-- Ordered semantic version triple `(major, minor, patch)`. -/
structure SemVer where
  major : Nat
  minor : Nat
  patch : Nat
  deriving DecidableEq, Repr

/-- Lexicographic `≤` on semantic versions. -/
def verLe (a b : SemVer) : Bool :=
  a.major < b.major ||
    (a.major == b.major &&
      (a.minor < b.minor || (a.minor == b.minor && a.patch ≤ b.patch)))

theorem verLe_trans {a b c : SemVer} (h1 : verLe a b = true) (h2 : verLe b c = true) :
    verLe a c = true := by
  unfold verLe at *
  simp only [Bool.or_eq_true, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq] at *
  omega

/-- Half-open/closed version interval `[minVer, maxVer]` with explicit exclusion list. -/
structure VersionInterval where
  minVer : SemVer
  maxVer : SemVer
  excluded : List SemVer

def inInterval (v : SemVer) (r : VersionInterval) : Bool :=
  verLe r.minVer v && verLe v r.maxVer && !r.excluded.any (fun e => e == v)

/-- Narrowing a constraint interval (raising min, lowering max, or adding exclusions)
    can only shrink the set of permitted versions (monotone subset soundness). -/
theorem interval_narrowing_subset (v : SemVer) (rOld rNew : VersionInterval)
    (hMin : verLe rOld.minVer rNew.minVer = true)
    (hMax : verLe rNew.maxVer rOld.maxVer = true)
    (hExcl : ∀ e, e ∈ rOld.excluded → e ∈ rNew.excluded)
    (hInNew : inInterval v rNew = true) :
    inInterval v rOld = true := by
  unfold inInterval at *
  simp only [Bool.and_eq_true, Bool.not_eq_true', List.any_eq_false] at *
  refine ⟨⟨verLe_trans hMin hInNew.1.1, verLe_trans hInNew.1.2 hMax⟩, ?_⟩
  intro e he
  exact hInNew.2 e (hExcl e he)

/-! ## Policy gate fail-closed override invariance (`pkg/policy.Evaluate` + CLI exit code) -/

structure PolicyConfig where
  blockBreaking : Bool
  blockWarnings : Bool
  blockDowngrades : Bool
  maxBumpRank : Nat

def bumpRank : BumpType → Nat
  | BumpType.patch => 1
  | BumpType.minor => 2
  | BumpType.major => 3
  | _ => 0

def policyViolationCount (p : PolicyConfig) (s : DiffSummary) : Nat :=
  (if p.blockBreaking && s.totalBreaking > 0 then 1 else 0) +
  (if p.blockWarnings && s.totalWarnings > 0 then 1 else 0) +
  (if p.blockDowngrades && s.isDowngrade then 1 else 0) +
  (if p.maxBumpRank > 0 && bumpRank s.bump > p.maxBumpRank then 1 else 0)

/-- Mirrors the CLI exit-code gate in `cmd/tfastdiff/main.go`:
    `if (enforceExit1 && !CanSafelyUpdate) || len(PolicyViolations) > 0 { return 1 }`. -/
def cliExitCode (enforceExit1 : Bool) (s : DiffSummary) (policyViolations : Nat) : Nat :=
  if (enforceExit1 && !canSafelyUpdate s) || policyViolations > 0 then 1 else 0

theorem policy_violation_forces_exit_one (enforceExit1 : Bool) (s : DiffSummary)
    (v : Nat) (hv : v > 0) :
    cliExitCode enforceExit1 s v = 1 := by
  unfold cliExitCode
  simp [hv]

theorem enforced_unsafe_forces_exit_one (s : DiffSummary) (v : Nat)
    (hUnsafe : canSafelyUpdate s = false) :
    cliExitCode true s v = 1 := by
  unfold cliExitCode
  simp [hUnsafe]

theorem safe_without_violations_exits_zero (enforceExit1 : Bool) (s : DiffSummary)
    (hSafe : canSafelyUpdate s = true) :
    cliExitCode enforceExit1 s 0 = 0 := by
  unfold cliExitCode
  simp [hSafe]

theorem policy_block_breaking_sound (p : PolicyConfig) (s : DiffSummary)
    (hBlock : p.blockBreaking = true) (hBreak : s.totalBreaking > 0) :
    policyViolationCount p s > 0 := by
  unfold policyViolationCount
  simp [hBlock, hBreak]
  omega

end TerraformAstFormal
