package syncdecide

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// playSeed plays one random history of a mix.
func playSeed(t *testing.T, name string, seed int64) {
	t.Helper()

	all := mixes()
	at := slices.IndexFunc(all, func(m mix) bool { return m.name == name })
	require.GreaterOrEqual(t, at, 0, "no mix %q", name)
	end := newRandomRun(&all[at], seed).playSafely()
	require.Empty(t, end.bad)
	require.Empty(t, end.returned)
	require.Empty(t, end.twice)
}

// Validates: R-2.4.12
//
// Sync made a file here while a folder could not be read, and the user moved it
// into that folder before any look had seen it. The folder was unreadable before,
// so the file is gone from OneDrive until the folder can be read; its content
// is never lost.
func TestModel_Seed5000331_AFileMovedIntoAnUnreadableFolderGoesUpAgain(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 5000331)
}

// Validates: R-2.17.13
//
// Two folders want one name, and what is in one of them is settled and left out
// of the part of the drive to decide on.
func TestModel_Seed7001183_AFolderWithSettledThingsInItDoesNotGiveWay(t *testing.T) {
	t.Parallel()

	playSeed(t, "no birth times", 7001183)
}

// Validates: R-2.12.9
//
// The last of a ring of moves gave the file its new name and could not take the
// temporary one away. The step that was to do so was cut off as well.
func TestModel_Seeds5003774And5005939_ATemporaryNameIsNotTakenForAFile(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 5003774)
	playSeed(t, "everything", 5005939)
}

// Validates: R-2.17.4
//
// Taking back a folder's move ends the ring that was the reason for it, and for
// what goes back with it, which may still stand under a temporary name.
func TestModel_Seed5008034_WhatGoesBackWithAFolderGoesBackForGood(t *testing.T) {
	t.Parallel()

	playSeed(t, "no birth times", 5008034)
}

// Validates: R-2.17.13
//
// An empty folder that gives way to another one of its name can be under a
// temporary name too, and still gives way.
func TestModel_Seeds3002009And7002615_AFolderSetAsideStillGivesWay(t *testing.T) {
	t.Parallel()

	playSeed(t, "both sides", 3002009)
	playSeed(t, "no birth times", 7002615)
}

// Validates: R-2.4.12
//
// An old listing shows a file the user had removed on OneDrive, equal to a new
// one here whose name is spelled otherwise.
func TestModel_Seed9006052_AFileNothingWasAgreedOnIsNotDeleted(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 9006052)
}

// Validates: R-2.4.12
//
// A file was out of sight and is back as it was: a part of the drive must have
// it in, since what is remembered of it changes.
func TestModel_Seed9004797_WhatWasOutOfSightIsInThePart(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 9004797)
}

// Validates: R-2.17.13
//
// The user swapped two files of equal content while sync was deleting one.
func TestModel_Seed3003092_WhichOfTwoEqualFilesWentIsNoLoss(t *testing.T) {
	t.Parallel()

	playSeed(t, "crashes", 3003092)
}

// Validates: R-2.17.13
//
// What goes back with a folder's move can be a file still to be made here. It
// goes back for good, though the ring that was the reason ends before it is.
func TestModel_Seed11000017_WhatIsStillToBeMadeGoesBackForGood(t *testing.T) {
	t.Parallel()

	playSeed(t, "links", 11000017)
}

// Validates: R-2.17.13
//
// The ring that takes back a folder's move ends at once, since one of its
// folders is brought together with another that was made here.
func TestModel_Seed15003428_AMoveTakenBackStaysSo(t *testing.T) {
	t.Parallel()

	playSeed(t, "links", 15003428)
}

// Validates: R-2.17.1
//
// On a disk without file identities two files of equal content, each just where
// and as it was, stay the items they were.
func TestModel_Seed15004279_EqualFilesInTheirPlacesStayTheItemsTheyWere(t *testing.T) {
	t.Parallel()

	playSeed(t, "no identity", 15004279)
}

// Validates: R-2.4.12
//
// A scan raced with a swap and saw a folder in neither place. The file that has
// the folder's name since is no item of the folder's.
func TestModel_Seed33008142_AFolderOutOfSightIsNotTheFileAtItsName(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 33008142)
}

// Validates: R-2.4.12, R-2.12.9
//
// The user deleted a file on OneDrive just before sync wrote a new version into
// it, and sync was cut off. The file is not there, which counts only once
// OneDrive must show what sync wrote; then the version here goes up as a new file.
func TestModel_Seed55009717_AFileGoneAsItWasWrittenIsMissedOnlyForAWhile(t *testing.T) {
	t.Parallel()

	playSeed(t, "crashes", 55009717)
}

// Validates: R-2.12.9
//
// OneDrive was listed between the note of a temporary name and the rename, and
// the result was lost. The name taken for the user's stayed for good.
func TestModel_Seed39008718_ATemporaryNameSeenLateIsTakenAway(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 39008718)
}

// Validates: R-2.17.13
//
// A folder that gave way is deleted on both sides. Between the two deletes the
// second one is still decided.
func TestModel_Seed73011531_AFolderThatGaveWayGoesOnBothSides(t *testing.T) {
	t.Parallel()

	playSeed(t, "both sides", 73011531)
}

// Validates: R-2.12.9
//
// A cut move left a file under a temporary name too, and the user moved its other
// name away just before the next step. That step's note must not replace the one that
// knows the temporary name, which would stay for good.
func TestModel_Seed21134696_ATemporaryNameLeftAloneIsStillKnown(t *testing.T) {
	t.Parallel()

	playSeed(t, "crashes", 21134696)
}

// Validates: R-2.12.9
//
// As above, but the user swapped the file with another one, which has its name now.
func TestModel_Seed61082353_ATemporaryNameOfASwappedFileIsStillKnown(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 61082353)
}

// Validates: R-2.12.9
//
// An item under a temporary name was to be given another one, and the run was
// killed after the note and before the rename. The name it still has is the one
// known before, not the one in the note, and must not become its real name.
func TestModel_Seed310076292_ANoteNeverCarriedOutKeepsTheNameKnownBefore(t *testing.T) {
	t.Parallel()

	playSeed(t, "clock set back", 310076292)
}

// Validates: R-2.8.10
//
// The user swapped two folders just before one was to be moved. The other one, which
// has its name now, is not moved in its place.
func TestModel_Seed21126986_AFolderSwappedInIsNotMovedForTheOther(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 21126986)
}

// Validates: R-2.12.9
//
// The answer to a move was lost. A direct read showed its result while OneDrive still
// listed the temporary name of before, and then the user deleted the folder. Another old
// listing does not prove that the user gave the folder the temporary name.
func TestModel_Seed41069467_AnOldListingAfterALostAnswerIsNoEvidence(t *testing.T) {
	t.Parallel()

	playSeed(t, "clock set back", 41069467)
}

// Validates: R-2.17.13
//
// The user renamed a folder that then gave way. When it is deleted on one side, its
// name on the other is no change that delete had not seen, and what the user deleted
// in it stays deleted.
func TestModel_Seed41130368_ARenamedFolderThatGaveWayStaysDeleted(t *testing.T) {
	t.Parallel()

	playSeed(t, "both sides", 41130368)
}

// Validates: R-2.2.4
//
// The user swapped two files of equal content just before one was to be written. The
// other one, which has its name now, is not replaced: it can be the last copy.
func TestModel_Seed41045337_AFileSwappedInIsNotReplacedForTheOther(t *testing.T) {
	t.Parallel()

	playSeed(t, "crashes", 41045337)
}

// Validates: R-2.8.10
//
// A second name of a file here and OneDrive's file of another spelling were one
// item to sync, and the user deleted that name. OneDrive's file goes to the
// recycle bin, and the user wants it no more though the first name is still here.
func TestModel_Seed310068351_ASecondNameDeletedHereGoesOnOneDrive(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 310068351)
}

// Validates: R-2.8.10
//
// As above, but the file became another item here: the user gave it that one's name.
func TestModel_Seed310067386_AFileThatBecameAnotherItemGoesOnOneDrive(t *testing.T) {
	t.Parallel()

	playSeed(t, "one-way crashes", 310067386)
}

// Validates: R-2.4.12
//
// Two folders could not be read, and the user moved one into the other. The first
// scan that shows it missing is later than the one that found the other one
// unreadable, so it is deleted on OneDrive, and is still here.
func TestModel_Seed310052410_AnUnreadableFolderMovedIntoAnotherIsMissingSinceThen(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 310052410)
}

// Validates: R-2.12.9
//
// A file that is only here stood under a temporary name when the disk showed
// nothing for one look. Once the disk is back the name is still known as one of
// sync's.
func TestModel_Seed730016364_ATemporaryNameOnADiskThatWasAwayIsStillKnown(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 730016364)
}

// Validates: R-2.17.13
//
// On a disk that tells no identities a folder was moved here, and on OneDrive to
// the same name, where a file in it got another spelling. The folders are one, so
// the file did not move here, and OneDrive's spelling stands from the first look.
func TestModel_Seed730013167_WhatIsInFoldersThatAreOneIsDecidedAsInOne(t *testing.T) {
	t.Parallel()

	playSeed(t, "no identity", 730013167)
}

// Validates: R-2.17.2, R-6.4.9
//
// A file was deleted on OneDrive and here, and the user put their last file with
// its content at its name before sync carried out the delete. That one stays.
func TestModel_Seed740056091_AnEqualFilePutThereSinceIsKept(t *testing.T) {
	t.Parallel()

	playSeed(t, "clock set back", 740056091)
}

// The user moved a file that sync had taken for one with OneDrive's, deleted it
// before sync looked, and put an equal file at its last name. Sync never knew the
// first one there, so the other is a new file and the delete stands.
func TestModel_Seed750028655_AFilePutWhereSyncKnewNoneIsNew(t *testing.T) {
	t.Parallel()

	playSeed(t, "one-way", 750028655)
}

// Validates: R-2.4.12
//
// A folder that two links show as well is renamed, and a link to it breaks, which they
// show in it. Each place of the folder keeps its item, and so each of the broken link.
func TestModel_Seed2029724_ABrokenLinkThatLinksShowKeepsItsItems(t *testing.T) {
	t.Parallel()

	playSeed(t, "nested followed links", 2029724)
}

// Validates: R-2.4.12
//
// A link that broke has the name of a synced folder in another case, which waits for it.
func TestModel_Seed2030611_ABrokenLinkHoldsItsNameInEveryCase(t *testing.T) {
	t.Parallel()

	playSeed(t, "nested followed links", 2030611)
}

// Validates: R-2.4.12
//
// A link broke in a folder that is there under a new identity, so that only its place
// tells which item the link's is.
func TestModel_Seed2000087_ABrokenLinkInAFolderWithANewIdentityKeepsItsItem(t *testing.T) {
	t.Parallel()

	playSeed(t, "nested followed links", 2000087)
}

// Validates: R-2.4.12
//
// A folder that a link in it shows too is moved with a broken link in it. The folder's
// item goes to where the folder is, and the link's to where the link is.
func TestModel_Seed7005925_AFolderThatShowsItselfMovesWithItsBrokenLink(t *testing.T) {
	t.Parallel()

	playSeed(t, "nested followed links", 7005925)
}

// Validates: R-2.4.12
//
// A folder that a link leads to is deleted. A new one gets its number, on a disk that tells
// no birth times, and a new link: that looks like the old one renamed, at two new places.
func TestModel_Seed7003135_ABrokenLinksItemGoesToALinkToAFolderWithTheOldNumber(t *testing.T) {
	t.Parallel()

	playSeed(t, "followed links, no birth times", 7003135)
}

// Validates: R-2.4.12
//
// A file that a link leads to is saved as a new one. The link does not hold the content of
// before, so sync may replace that on OneDrive.
func TestModel_Seed11019088_AFileThatALinkLeadsToIsSavedAnew(t *testing.T) {
	t.Parallel()

	playSeed(t, "followed links", 11019088)
}

// Validates: R-2.4.12
//
// A folder with a broken link in it is moved, a new link to it takes its name, and the
// folder above that, two up, is moved into it. The one between them has no place before
// that one has.
func TestModel_Seed11004476_AFolderWaitsForTheOneAboveIt(t *testing.T) {
	t.Parallel()

	playSeed(t, "nested followed links", 11004476)
}

// Validates: R-2.4.12
//
// A folder with a link to itself and a broken one is moved into the folder that the broken
// one led to. Its item has the first choice of where it stands, before that link's.
func TestModel_Seed11044391_AFolderThatShowsItselfMovesIntoOneThatWasInIt(t *testing.T) {
	t.Parallel()

	playSeed(t, "nested followed links", 11044391)
}

// Validates: R-2.4.12
//
// A file that a link leads to is deleted. A new one with the same content gets its number,
// on a disk that tells no birth times, and a new link: that looks like the old one renamed,
// at two new places.
func TestModel_Seed32009234_ABrokenLinksItemGoesToALinkToAnEqualFileWithTheOldNumber(t *testing.T) {
	t.Parallel()

	playSeed(t, "followed links, no birth times", 32009234)
}

// Validates: R-2.17.1, R-2.15.3
//
// OneDrive loses a folder that this side never had, and one that was in it is to be made
// there again: it is still named by where it was, and so is what it was in.
func TestModel_Seed4207_AFolderOneDriveLostKeepsItsPlace(t *testing.T) {
	t.Parallel()

	playSeed(t, "lost and let go", 4207)
}

// Validates: R-2.17.1
//
// The tree here is let go while something still has its last place in a folder of it.
func TestModel_Seed134_AFolderLetGoKeepsItsPlace(t *testing.T) {
	t.Parallel()

	playSeed(t, "lost and let go", 134)
}

// Validates: R-2.4.12, R-6.2.14
//
// The user moves a file out of a folder and deletes that, and the next two scans miss the file.
// The folder is not made again for it.
func TestModel_Seed2533_AFolderWaitsWithWhatWasInIt(t *testing.T) {
	t.Parallel()

	playSeed(t, "one side, slips", 2533)
}

// Validates: R-2.4.12, R-2.3.1
//
// The next scan misses what the user moved away, and something else has its name. That waits,
// and gets no conflict name.
func TestModel_Seeds850And1306_WhatTakesAnUnknownNameWaits(t *testing.T) {
	t.Parallel()

	playSeed(t, "one side, slips", 850)
	playSeed(t, "one side, slips", 1306)
}

// Validates: R-2.4.12
//
// The next scan misses a folder that another one is moved into, which was deleted here. What is
// in it waits with it.
func TestModel_Seed410046982_WhatIsInAnUnknownFolderWaitsWithIt(t *testing.T) {
	t.Parallel()

	playSeed(t, "slips and crashes", 410046982)
}

// Validates: R-2.4.12, R-2.12.8
//
// A scan misses a file or a folder that stands under a temporary name, and says that it cannot say
// where it is: while the user puts another file where it goes, while an equal file stands there, or
// when OneDrive never had it. What sync named stays known by that name, so none is left.
func TestModel_SeedsOfTemporaryNamesThatAScanMisses(t *testing.T) {
	t.Parallel()

	for _, seed := range []int64{
		30000133, 5020133, 1000024556, 2000012139, 2000044592, 1000011715, 4000029143,
		91000118877, 91000222820, // it is gone when it is to be hashed, and OneDrive had lost it
	} {
		playSeed(t, "slips and crashes", seed)
	}
}

// Validates: R-2.4.12, R-2.12.8
//
// Sync noted a delete of what stands under a temporary name, and a look lacks that name. The delete
// is not taken for done at that look.
func TestModel_Seed31000000968_AnAwaitedItemComesBeforeItsBegunDelete(t *testing.T) {
	t.Parallel()

	playSeed(t, "swaps cut short", 31000000968)
}

// Validates: R-2.4.6, R-6.1.1
//
// Two links to one folder have gone from their places, and one new one is there. Which of
// the two it is does not hang on what else has entries in it and stays as it was, which is
// left out of the part of the drive to decide on.
func TestModel_Seeds770010813And790009545_WhatIsLeftOutDoesNotChooseForOthers(t *testing.T) {
	t.Parallel()

	for _, seed := range []int64{770010813, 790009545} {
		playSeed(t, "nested followed links", seed)
	}
}

// Validates: R-2.17.1
//
// The user makes a file, someone makes an equal one on OneDrive under the same name in
// another case, and the user deletes theirs once a sync took the two for one. Another file
// of the user's with that content gets the name. It is a file of its own, so OneDrive's
// copy of the deleted one goes.
func TestModel_Seed792001193_AFilePutWhereAnotherWasDeletedDoesNotBringThatBack(t *testing.T) {
	t.Parallel()

	playSeed(t, "one-way crashes", 792001193)
}

// Validates: R-2.4.6, R-2.4.12
//
// A followed link is moved into the folder it leads to. No scan goes into it any more, so what
// OneDrive has in it stays.
func TestModel_Seed139_ALinkThatLeadsBackKeepsWhatWasInIt(t *testing.T) {
	t.Parallel()

	playSeed(t, "nested followed links", 139)
}

// Validates: R-2.4.12, R-2.17.1
//
// A folder that a scan cannot find gives its place here to another item. What was in it is looked
// for where OneDrive has the folder.
func TestModel_Seeds880028335And880045612_AFolderThatGaveItsPlaceUpStillLeadsToWhatIsInIt(t *testing.T) {
	t.Parallel()

	for _, seed := range []int64{880028335, 880030631, 880036464, 880045612} {
		playSeed(t, "slips and crashes", seed)
	}
}

// Validates: R-2.4.6, R-2.4.12
//
// OneDrive moves things into links that lead back here and out of them. What it takes out of one
// comes here, where nothing of it was.
func TestModel_Seeds300And1055_WhatOneDriveTakesOutOfALinkComesHere(t *testing.T) {
	t.Parallel()

	playSeed(t, "followed links", 300)
	playSeed(t, "nested followed links", 1055)
}
