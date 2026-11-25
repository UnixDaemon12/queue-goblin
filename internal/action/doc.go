// Package action is the contract for Queue Goblin's fix-it actions: the only
// requests Queue Goblin sends that change Sonarr, Radarr or Seerr, and only when
// QUEUE_GOBLIN_ACTIONS switches their verb on and a signed-in admin confirms
// each one with the Queue Goblin password. The server's POST /actions, its
// confirmation page and the password forms' wrong-password counter use
// it, and queue-goblin serve wires it (cmd/queue-goblin/actions.go): it reads
// QUEUE_GOBLIN_ACTIONS, builds the writers of the verbs that are on, and gives
// the server the Backend that runs them. A verb is on only when it is
// named and this Queue Goblin has its code; with none on, the server gets no
// Backend, so POST /actions answers a signed-in form as an unknown path
// and no action can run.
//
// The package holds pure types and makes no request and no file write of
// its own:
//
//   - the verb words and their parser (ParseSet, ParseSearchBudget);
//   - the target tuple and the strict form reader (Target, ParseForm);
//   - the plan, the result and the refusal a backend gives, and the Backend
//     interface cmd/queue-goblin implements (Plan, Result, Refusal, Backend);
//   - the limits (Limiter), the single-use confirmation tickets
//     (TicketStore) and the per-session wrong-password counter (Strikes),
//     all with an injected clock, all in memory only.
//
// The server keeps HTTP, sign-in and the handler order; the backend owns
// every app call. The S numbers in comments are the rules of the actions
// design; docs/actions.md says what each action sends and how to turn
// them on.
package action
