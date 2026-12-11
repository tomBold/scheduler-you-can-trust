# Design

Written for whoever picks this up next.

**This is an outline.** Nothing below is decided yet, and the code is a skeleton that only serves `/healthz`. Each section says what it has to answer.

## Guarantee

TODO: at-least-once or at-most-once, stated in one or two sentences, and why.

TODO: what the guarantee costs, in plain words (what can still go wrong, and how someone would see it).

## How the code keeps the guarantee

TODO: the order of database writes around starting a command, and what the service does at startup with runs that were in progress when it died.

TODO: how the kill test proves it, and what the test does not prove.

## Decisions

TODO: one entry per decision, with the reason. Expected entries:

- Storage
- How the service finds due jobs
- Runs that came due while the service was down
- A run that is due while the previous run of the same schedule is still going
- Shutdown on SIGTERM versus a hard kill
- Timezones and daylight saving time
- Limits on a command: maximum runtime, output size

## Designs I dropped

The brief asks for two.

TODO: design 1 and why it was dropped.

TODO: design 2 and why it was dropped.

## Assumptions

Things the brief did not say.

TODO: for example who may call the API, what a command may do, how late a run may start.
