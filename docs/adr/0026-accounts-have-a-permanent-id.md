# 0026. An account has a permanent ID, and its address is one attribute

- Status: accepted
- Date: 2026-12-24

## Context and problem

Accounts, drives, config sections, sign-in files, state databases, shortcut child mounts and upload sessions need a key that names their account. An email address is a poor one: it can change, and a personal and a work or school account can share one. With the address as the key, a change of it has to rename all of those together, across the data directory, the config file and the catalog, which no single write covers; and two accounts at one address need rules that guess which of them a file belongs to (R-3.2.6, R-3.2.7, R-3.7).

## Decision drivers

- a change of address touches one record, also while a sync runs
- two accounts never share a key, so nothing on disk is ever guessed at
- a sign-in to an account that is known, was purged, or whose catalog is lost finds its sections and stores
- names of files and lines of logs reveal nothing private
- `config.toml` stays readable and editable by hand

## Considered options

### The address as the key, with renames

- Good: names read well
- Bad: a journal, a rename of every store under its lock, a refusal to sync while a change is unfinished, a list of former addresses for other config files, and rules for whose a file is
- Failure modes: a change cut short leaves half the names new; a store in use blocks the change; a file whose owner cannot be told stays behind

### A random ID made at the first sign-in

- Good: reveals nothing; no dependency on Graph's IDs
- Bad: only the catalog knows whose it is
- Failure modes: a lost or removed `catalog.json` gives the account a new ID at the next sign-in, and every section and store of the old one is orphaned; two computers never agree

### Graph's user ID itself

- Good: permanent and unique without any work
- Bad: a personal account's user ID opens its public profile, and file names and log lines get pasted into issues
- Failure modes: a pasted log names the person

### A digest of the account's type and Graph's user ID

- Good: the same on every sign-in and computer, one per account, and nobody can go from it to the account
- Bad: not readable, so every place a person meets it needs the address beside it
- Failure modes: someone who already has a user ID can check whether it is the account; a new user ID for the same person is a new account, which starts from a merge and deletes nothing

## Decision

The digest: twelve lower-case letters and digits (`driveid.AccountID`). It takes the place of the account in every canonical ID, so every key derived from one holds it. The address is the `email` field of the account's catalog record and of nothing else, updated in one write. What a person types may be an address: it is turned into an ID once, at the edge, and refused with the candidates when two accounts have it. New config sections carry the address as a comment that nothing reads.

## Consequences

A new address needs no rename, no lock on a store and no recovery. Two accounts at one address are simply two accounts. A drive's account is read from its ID, so the catalog records no owner. In exchange, a section written by hand needs the ID, which `drive list` shows, and messages must print the address beside or instead of the ID where a person reads them. An address must never become part of a key, a file name or a stored default name again; the grammar of an account ID, which no address fits, makes a canonical ID with one fail to parse.

## Confirmation

- `TestAccountID_IsTheSameForEverySignInToOneAccount`, `TestAccountID_TellsAccountsApart`, `TestAccountID_FitsNamesAndGivesNothingAway` (R-3.2.6)
- `TestCanonicalID_RefusesAnAccountThatIsNoID`, `TestTwoAccountsAtOneAddress_ShareNothingAndTheAddressNamesNeither` (R-3.2.7)
- `TestRecordAccountIdentityCheck_ANewAddressChangesTheCatalogRecordAlone` (R-3.7.2)

## Retirement proof

Graph would have to stop giving an account one lasting user ID, shown by two sign-ins to one account that answer with different IDs.

## Reversal plan

Change what `driveid.AccountID` returns. Every key changes with it, so each user signs in again and each state database is rebuilt from both sides, with no delete. The cost is one full comparison per drive.
