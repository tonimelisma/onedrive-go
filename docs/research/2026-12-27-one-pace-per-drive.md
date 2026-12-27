# One pace per drive

- Date: 2026-12-27
- Status: research record; it describes what was measured then, not current behavior.
- Change: one rule for how many steps may wait for OneDrive's answer, in place of the
  slow start of a plan and the ramp that released the work behind a throttle
  ([sync-engine.md](../design/sync-engine.md), "The pace of a drive").

## Question

Two mechanisms doubled a number: the *cold start* let a plan begin with two transfers
and doubled that per round of completions; the *release ramp* let the work behind a
throttle out in batches and doubled those. What did each protect, and could one rule
do both? The cold start had a known fault: it counted a transfer until its end, so two
long ones at the start of a plan held up all the rest of it.

Both come from live runs of 2026-11-01. The ramp: a trial that succeeded released all of
10,000 uploads at once, and the client sent 22 to 28 requests a second, of which 3,167 and
then 5,416 in five minutes were 429s, for about ten files uploaded. The cold start: eight
workers of small uploads sent 19 requests a second from the first moment and met the first
429 within a minute.

## Method

The real engine in virtual time (`testing/synctest`) against a drive that is a token
bucket: three requests a file, a `Retry-After`, and a penalty that grows with every
request made inside it. 8 workers, 10 requests a second, a full bucket of 100 and a wait of
30 s unless a row says otherwise. Each cell is the time to sync everything and the number
of 429s.

## What each of the two did

1,500 files, 150 ms a request, the old code with either mechanism switched off:

| drive | both | no cold start | no ramp | neither |
| --- | --- | --- | --- | --- |
| wait 5 s | 464 s, 185 | 464 s, 182 | 499 s, 360 | 498 s, 360 |
| wait 30 s | 1412 s, 166 | 1451 s, 170 | 1941 s, 288 | 1940 s, 288 |
| 3 requests a second | 2366 s, 728 | 2433 s, 770 | 2997 s, 1328 | 2996 s, 1327 |

The ramp did the pacing. The cold start made a difference only where a plan begins into a
limit that is already used up (20 files): 2 instead of 8 429s and 36 instead of 54 s, and
with 32 workers 2 instead of 20 and 35 instead of 89 s. On a drive without a limit it cost
nothing worth naming (400 files, 23 against 22 s).

## One rule for both

600 files unless named:

| drive | two mechanisms | one pace |
| --- | --- | --- |
| 150 ms, wait 5 s | 185 s, 78 | 183 s, 25 |
| 150 ms | 596 s, 73 | 426 s, 34 |
| 150 ms, 5 requests a second | 1400 s, 168 | 749 s, 32 |
| 150 ms, 32 workers | 1352 s, 284 | 582 s, 79 |
| 150 ms, 30 requests a second, 16 workers, 1,200 files | 457 s, 75 | 312 s, 36 |
| 420 ms, wait 5 s | 185 s, 48 | 201 s, 20 |
| 420 ms | 431 s, 44 | 319 s, 20 |
| 420 ms, 5 requests a second | 1266 s, 165 | 589 s, 22 |
| 420 ms, 32 workers | 2176 s, 544 | 457 s, 62 |
| 420 ms, 30 requests a second, 16 workers, 1,200 files | 233 s, 25 | 186 s, 6 |
| 20 files into a used-up limit | 36 s, 2 | 36 s, 2 |
| 400 files, no limit | 23 s, 0 | 23 s, 0 |

How slowly the pace grows from the threshold on decides most of it (600 files, 150 ms):
by one a round 771 s and 112 429s, every fourth round 524 s and 52, every sixteenth 428 s
and 36. OneDrive counts over minutes, so a fast climb passes the limit long before it is
told.

## A pace of a plan, or of the drive

In the first version of the rule each plan began the pace anew, with the threshold kept.
A watch replans at every save, so the answers of a round were thrown away before it was
full. 600 new files beside another file saved every 0.4 s, 50 ms a request, 8 workers, in
real time: 19 s with 8 steps out at most, and after one earlier 429 114 to 135 s with 1.
With a pace that belongs to the drive and forgets after five minutes: 19 s, and 30 s after
an earlier 429, with 8 out at most in both.

The table above is of one-shot passes, which build a new scheduler each: measured again
with the final rule, no time differs by more than 7%, which is what two runs of one version
differ by.

Two variants were tried on the final rule. Eight or twelve rounds a step in place of
sixteen: 880 s and 842 s in place of 755 s at 150 ms and 5 requests a second, and nothing
gained that is worth it elsewhere. A threshold of at least two steps, as TCP has it: 860 s
there, with 22 pauses in place of 17.

## Decision

One rule. It is faster in all but one of the throttled cases, costs fewer 429s in each, and
a transfer whose bytes move no longer counts, which ends the fault.

## Limits

- The numbers are a model's. The 16 rounds are chosen on it, not on a live drive.
- With short waits (420 ms, wait 5 s) the slower climb costs 9% of the time.
- After a 429 that had a passing cause the climb is slow, until five minutes after the
  pause: from 4 to 8 steps takes 352 answers, at half the full speed or more. From one step
  to 8 it takes 448, so four piles of 100 files within these minutes reach 7.
