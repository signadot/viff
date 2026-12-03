// Package lp is a library for writing a design down as a small model in Go,
// searching the model whole, and holding the code to it.
//
// A model is about one thing (a run of a task, a charter): its state is a
// small struct, what may happen to it is a list of steps, and what must stay
// true of it is a list of statements. [Explore] visits every state the steps
// can reach and says, of each statement, whether it holds, with a shortest
// way to break it where it does not. That is the first use, and needs nothing
// else: the designs in internal/trigger/design are models and their tests.
//
// The rest of the package does three more things with a model:
//
//   - [Join] runs two models together, to check that each does to the facts
//     they share only what the other supposes it does.
//   - The markers let the code say, as it runs, which step of the model it is
//     taking and which fact it changed. [Result.Follow] sets what one run
//     said beside the model and finds where the run left it.
//   - A [Driver] brings about, in a real world built for a test, what the
//     model says may come from outside, in every order the model allows, and
//     checks what the code then does.
//
// Each section below uses only terms the sections before it define. Where
// one mentions something later, it is a pointer ahead, not needed to read it.
//
// # The thing a model is about
//
// The state of a model is a struct S, with comparable fields: it is the state
// of one thing. A K names one of them, so that the code can say which it
// means. [About] declares the pair, and everything after is declared of it:
//
//	type Charter struct{ Up bool; Added, Processed uint8; ... }
//	type Key string
//
//	var Charters = lp.About[Charter, Key]("a charter")
//
// Keep S small: its fields are counters and flags that stand for what the
// code keeps, bounded so the search ends. Exploring visits every value of S
// that the steps can reach, so a field that can grow without bound makes a
// search that does not end.
//
// # Processes
//
// A [Process] is something that can die and start again, losing what it
// held in memory: viffd, an engine. [NewProcess] declares one, and the
// process it runs inside, if any; when that one dies, this one dies with it.
// [World] is where a step runs that is nobody's in the system: a task ending
// where it runs, a network parting.
//
//	var Engine = lp.NewProcess[Key]("engine", nil)
//
// # Facts
//
// A fact is one field of S, declared once with where it lives. The fact is
// named for the field ("Live", or "Tasks[1].Live" for a field inside an array
// of structs), and that name is what every report and every marker uses.
// Where a fact lives says what a crash does to it:
//
//   - [Store]: in the store; it survives every crash.
//   - [Rebuilt]: in a process's memory, and can be had again from the store.
//   - [Disposable]: in memory; losing it loses nothing anybody is owed.
//   - [Owed]: in memory, and losing it would lose an obligation. It names the
//     fact in the store that carries the obligation. The model then has the
//     statement "Carried(name)": wherever the fact is set, its carrier is.
//   - [Alive]: the process is running.
//   - [OutsideFact]: another system's or the world's; this model does not
//     keep it.
//   - [GhostFact]: not in the system at all. It is what a statement needs to
//     remember: that a revision was once retired, how often a request was
//     answered.
//
// For example:
//
//	var (
//		Up    = lp.Alive(Charters, Engine, func(s *Charter) *bool { return &s.Up })
//		Added = lp.Store(Charters, func(s *Charter) *uint8 { return &s.Added })
//		Live  = lp.Owed(Runs, Viffd, func(s *Task) *Live { return &s.Live }, Claim)
//	)
//
// The declaration is a [*Fact], and [AnyFact] is the same without its value's
// type, which is what lists of facts hold.
//
// # Steps
//
// A step is a method on *S that answers whether it can be taken from the
// state it is given and, where it can, changes that state. A step that
// answers true and changes nothing is not taken. [NewStep] makes one, named
// for the method, and says which process its code runs in:
//
//	// Take: a match is waiting. Record it, unless its revision was cancelled.
//	func (s *Charter) Take() bool {
//		if s.Matched == 0 {
//			return false
//		}
//		...
//		return true
//	}
//
//	var Take = lp.NewStep(Charters, Engine, (*Charter).Take)
//
// A step that is not this concern's to take, but that it supposes somebody
// else may take at any time, is assumed: [Assumed] makes one. [AssumedOf]
// makes one and says whose it is supposed to be, a [Party] declared with
// [NewParty]: the charter a rule is of, the task a firing starts. [Steps]
// turns steps into the list a model holds.
//
// # Implied steps
//
// Some steps nobody writes, so that nobody can leave a fact out of them
// ([Model.AllSteps] adds them):
//
//   - Crash(p), for every process p some fact lives in. It can happen
//     whenever p holds anything, and it zeroes every fact in p's memory and
//     in the memory of every process inside p.
//   - New(p), for a process with an Alive fact: a new p comes to be, with
//     that fact true and nothing else in its memory.
//
// A step whose process, or the process that one runs inside, has an Alive
// fact is taken only while that fact is true.
//
// # Statements
//
// A [Statement] is something true of every state the steps can reach: a name
// and a func(S) bool. [Always] makes one of a method, named for the method.
// [Implies] is "when a, then b", which is how most statements read.
//
// # The model
//
// A [Model] puts the above together, for one concern:
//
//   - Name: what it is called in reports.
//   - Init: the state it starts in.
//   - Facts: every fact it has.
//   - Steps: what its own code may do.
//   - Always: what must hold in every state it reaches.
//   - Assumes: what it supposes others may do to the facts it shares with
//     them, and nothing about how. Alone, the model is explored with these
//     steps taken whenever they can be.
//   - Given: statements it rests on and does not show, true because of how
//     another concern works. Alone, the model is explored only through states
//     where they hold.
//   - Requires: by step name, what a step's caller owes it on entry. The
//     step's code does not check it and is asked to take the step only where
//     it holds. Exploring does not show it. A run does show it, where the run
//     takes the step (see Following a run).
//   - Dies: by process, what a crash takes with it beyond that process's own
//     memory: a task that ran inside it, say.
//   - Creates: the step by which one of the things the model is about comes
//     to be. It is taken from Init.
//   - Said: steps that are taken only when the code says so. A run that does
//     not mark one did not take it. A [Driver] sets this.
//   - As: the Party this model is, to a concern that supposes things of that
//     party (AssumedOf).
//   - Only: where set, the names of the only steps that can happen, implied
//     steps included. It is for a world narrower than the model's. A
//     [Driver] sets this.
//
// # Exploring a model
//
// [Explore] visits every state the model reaches, breadth first, and gives a
// [Result]:
//
//   - States: how many states it reached.
//   - Verdicts: for each statement, whether it holds. Where it does not, the
//     [Verdict] has a shortest trace, a list of hops ([Hop]) from Init to a
//     state that breaks it.
//   - Writes: for each fact, every step seen to change it. That is who writes
//     what, derived rather than declared.
//   - Dead: steps that were never possible. A dead step is almost always a
//     mistake in the model.
//   - Ruled: how many times a step was not taken because a Given would not
//     have held after it.
//   - Premises: see below.
//
// [Print] writes a model and its result as they are meant to be read: facts,
// who writes each, the steps, the verdicts, and a trace for each that fails.
// [Delta] is the facts that differ between two states.
//
// [Result.Reached] and [Result.Moves] walk the graph the search found. A
// test can drive real code along the shortest way to every state, take
// every step from there, and compare the store with the model each time.
// [Result.Stable] asks whether a condition, once seen true, can be made false
// by any of a given set of steps: whether a caller may rely on it after
// seeing it, or must look again where it acts.
//
// The tests of a model in this repository do two things. One explores the
// model and fails on a broken statement or a dead step. The other switches
// on, one at a time, each way the design was once written wrong, and checks
// that each breaks exactly the statements it should. That shows the search
// can fail, and fails where it is meant to.
//
// # Premises
//
// A statement found to hold holds only where what the model rests on does.
// [Model.Premises] lists those things one line each: the Givens, the assumed
// steps (grouped by whose they are supposed to be), what each step's caller
// owes, and the steps Only leaves out. Each check gives its own premises too:
// Result.Premises adds how many steps a Given ruled out; [Joined], a
// [Comparison] and a [Driver] each say theirs (below). Whoever reports a
// verdict should report these beside it, so that a pass does not claim more
// than was shown.
//
// # Two concerns: Join
//
// Two concerns meet at the facts they share. Each is written alone, with
// Assumes for what it supposes the other does. [Share] says that a fact of
// one and a fact of the other are the same fact. [View] says that the second
// sees the first's fact only through a function of it (a record's whole
// status, as "it says running"), and may not change it.
//
// [Join] explores the two together and gives a [Joined]:
//
//   - Unexpected: a step of one that changed a shared fact in a way the other
//     does not assume and does not let the world do.
//   - Broken: a statement of either that fails when the two run together.
//   - NotGiven: a Given of either that the two together do not keep.
//   - Unused: assumed steps the other concern never needed.
//   - Dead: steps never possible together.
//   - Premises: what still rests on something unchecked. That is what either
//     side supposes of a third party, what callers owe, and the steps Only
//     leaves out. Each side's Givens, and what each assumes of the other,
//     are checked by the join, so they are not listed.
//
// If there is nothing Unexpected and nothing NotGiven, whatever each concern
// showed alone is true of the two together.
//
// [Carry] lets a concern rest on another's statement without writing it out
// again in its own facts. It turns the statement into one over what the
// receiving concern can see, ready for that concern's Given. The statement
// must hold of the model it comes from, alone.
//
// [SeenBy] turns the events one concern's code reported into what the other
// sees of them: only the shared facts, named and valued as the second has
// them.
//
// # Places, and JoinEach
//
// A holder may have several of a thing: a package with places for runs of a
// task. [Places] declares that S has an array field of M, one M per place.
// A fact of M is declared once, of M, and [PlacesOf.At] and [PlacesOf.All]
// give it as a fact of the holder in a place. [SharedAt] puts a member's
// shared facts in place i. [AssumedEach] makes, for every place, a step the
// holder assumes somebody takes about what is in it.
//
// [JoinEach] joins a member model with a holder of n of them (1 to 4). One
// member is explored as its own model. The others are what the holder
// assumes of a member, taken. That stands for n real members so long as the
// real one does only what the holder assumes, which is what is checked. Two
// places stand for many, and are not many: what holds for two is not shown
// for three.
//
// # Marking the code
//
// The markers are calls the code makes to say what it is doing, in the
// model's terms. They are compiled in only with the proof build tag ([On]
// says whether they are). Without it, every marker does nothing and costs
// nothing.
//
// The code changes a fact through its declaration, and says which step it
// is taking, the way it would hold a mutex or open a span:
//
//	defer tasklp.TakeEnd.Begin(run).End()
//	...
//	tasklp.Live.Set(run, tasklp.LiveHooks)
//
// The markers are:
//
//   - [Fact.Set]: the fact, for the thing named by key, is now v.
//   - [StepOf.Begin]: the step starts. Every change this goroutine makes
//     until [Span.End] belongs to it. [Span.Cancel] says the step was not
//     taken after all.
//   - [ProcessOf.New] and [ProcessOf.Gone]: a process named by a key came to
//     be, or is gone with its memory. [Gone] says the same of a process
//     there is only one of, as far as one thing goes. [Under] says a thing is
//     now held by a process, so that what becomes of that process happens to
//     the thing too.
//   - [Invariant]: an expression ([Expr]) the code relies on at this point.
//     With the proof tag it is checked, and panics if false. [Fact.Now] in
//     it asks what the fact is in the model, of whoever is following the run
//     ([ModelNow]); where nobody is, the invariant is skipped.
//
// [Fact.Saw], [Fact.SawToo] and [SawAs] mark where the code reads a fact.
// They return what they are given and do nothing at run time. They are for a
// static reader of the source, the prover, which is a module of its own and
// reads these markers as statements about the code.
//
// A write to the store is a fact only once the store commits it, and a
// watcher may act on it before the writer hears back. So the store takes its
// place in the order of events before writing ([Place]), and reports each
// committed write ([Wrote]) as a [Written]. A package says which writes are
// which of its facts with [Bind], which registers a reader through [OnWrite].
// [Fact.SetAt] is Set at a place taken earlier.
//
// [BeginTest] and [EndTest] mark where each test's events start and stop.
// Each event is an [Event], written as a JSON line to the file named by
// $LP_OUT, or handed to a func set with [Tap]. Each event names the function
// that made it. A change made from a _test.go file carries [TestMark]
// ([ByTest]): it is a test arranging a state, not the code under test acting.
//
// # Following a run
//
// [ReadTrace] reads an $LP_OUT file, and [Sort] sorts events already in hand.
// Both give a [Trace]: one [Run] per test and per thing, plus what was said
// to excuse it (below).
//
// [Result.Follow] sets one run's events beside the model, given the facts
// the code marks at all. It gives an [Outcome] holding the findings
// ([Finding]), worded so that the same thing in forty runs is one finding.
// The rules are:
//
//   - A step the code marks, from Begin to End, must be that step of the
//     model. It must be possible where the run stood, and must change the
//     marked facts as the code did.
//   - What a step's caller owes (Model.Requires) must hold in some state
//     the run may stand in when the step is taken. The step is compared only
//     from the states where it does.
//   - A change made outside any marked step must be explained by one step of
//     the model, which is then counted as one the code takes without marking
//     it (Outcome.Unmarked).
//   - Steps run concurrently, so a step is placed where it made its last
//     change: that is when everything it does can be seen.
//
// Outcome also counts steps that write the store more than once
// (Outcome.Windows): a crash can fall between those writes, so such a step
// is not one step under a crash.
//
// A run can leave the model for a reason that is known, and the leaving can
// be said:
//
//   - [Discharge](t, what, reason), in a test: it is right that runs leave
//     the model here. The test put something else in place of the code, so
//     what happened is no evidence about that code.
//   - [TODO](t, what, reason) in a test, or [StepOf.TODO] or [Fact.TODO] in
//     the code under test for one thing: it is supposed right, nobody has
//     shown it yet, and it is listed every time until somebody looks.
//
// Either must be needed every time it is said, or it is stale, and a stale
// one fails. Neither excuses a statement of the model that a run shows false.
//
// [Result.Compare] follows every run in a Trace that is about the model, and
// takes what was said into account. It gives a [Comparison].
// [Comparison.Report] logs it, and fails the test on anything left the model
// that nothing excuses, on anything stale, and, where strict, on any TODO.
// It also logs the model's premises.
//
// # Driving the code
//
// A [Driver] runs the code from its model, in a world W built for the test:
//
//   - Model and Marked: the model, and the facts the code marks.
//   - Entries: the ways the world comes into the code. [Enter] is a step of
//     the world's, with how to bring it about. [Cause] is a step of the
//     code's own that waits on something from outside, with how to bring
//     that about. [EnterAs] is a Crash or New by name.
//   - [Must], given with an entry: steps the code must have taken once the
//     entry is brought about and the code has gone quiet. A step is required
//     only where it can be taken, and its Requires holds, in every state the
//     model may be in.
//   - Also: steps that happen in this world with nobody bringing them about.
//     Every other step of the world's is left out (Model.Only).
//   - Silent: steps of the code's own that it does not mark. Every other one
//     is taken only when the code says so (Model.Said).
//   - NoMust, Idle, Patience, Quiet: how a run is checked, and how the code
//     is known to have done all it will (below).
//
// [Driver.Paths] lists, up to a depth, one shortest path of entries to each
// distinct place the model can be brought to. [Driver.Orders] lists every
// order, which is many more, for where the order things arrive in is what is
// in question. [Driver.Run] brings one [Path] about in a world, one entry at a
// time. It waits each time for the code to go quiet, checks what Must, and
// follows the run. The result is a [Driven]. [Driver.Premises] says what the
// runs rest on: the steps left out, the Silent steps, NoMust, and a quiet
// that is only a guess.
//
// Whether code has done all it will is not guessed from how long it has
// been silent, if the code says so itself. Work in hand is held: [Hold]
// returns a [Ticket], and [Ticket.Done] releases it. [Go] runs a goroutine
// that counts as held from before it starts. A [Line] ([NewLine]) is a queue
// or channel: [Line.Put] says one more thing is on it and returns the ticket
// that travels with it, and whoever handles it calls Done. [Outside] says
// the caller now waits on something outside the code. A [Signal] is
// something the code waits on that somebody else fires. [Idle] answers
// whether nothing is held and nothing is on a line. A Driver with Idle set
// uses this. Without it, the Driver waits for Quiet to pass with no events,
// which is a guess.
//
// # Where to start
//
// To write a design down: declare the Thing, the processes, the facts and
// the steps in a package of its own (internal/trigger/design/revisions is
// one). Build the Model in a func. Then write a test that runs [Explore],
// logs Result.Premises, and fails on any verdict that does not hold or any
// dead step. Add the wrong variants next, so the test shows the search can
// fail.
//
// To hold code to the model, either walk the model's graph from a test
// against the real store ([Result.Moves]), or mark the code and set its runs
// beside the model ([Result.Compare], [Driver]).
package lp
