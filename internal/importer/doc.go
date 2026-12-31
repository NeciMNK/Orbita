// Package importer moves users from another installation into Orbita without breaking
// their clients: the VLESS UUID and the subscription token stay exactly the same, so
// configured apps and subscription links keep working after the DNS cutover.
//
// Data flow: Decode reads a bundle, Run validates each user, looks for collisions through
// a Target and, in ModeApply, inserts the user. A dry run executes the same code except
// for the insertion, so its report predicts the result. Afterwards the parity of each
// user is checked: the subscription server must see the same account as the old one.
//
// Boundaries: the bundle format is Orbita's own; converting the export of another
// product into it is up to the operator. The package neither locks nor stores anything.
// The Target must stay unchanged by others while Run works. See
// spec/features/billing-and-integrations.md.
package importer
