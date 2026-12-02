# Task: Fix concurrent logout

You were delegated this task by another agent session. Everything you need is below.

## Goal

Make logout safe under concurrency.

## Done when

go test -race ./auth/... passes

## Context summary

We found a race between Logout and Refresh.

## Relevant files

- auth/session.go:40-88
- auth/rotate.go:12
- README.md

## Logs

```
WARNING: DATA RACE
Read at 0x00c000
```

## Artifacts

- a-0123456789ab

## Images

- /home/u/.cce/attachments/s1/shot.png

## Notes from the user

Do not touch the DB schema.

## Additional instructions

- also add a test
  [image: /x.png]

## Reporting back

When finished, call the MCP tool `task_report` with task id `t-abc123def456` and a summary of what you did and the outcome against the done-when criteria. If you cannot continue, report that too, and say what you need.

=====
# Task: Fix concurrent logout

You were delegated this task by another agent session. Everything you need is below.

## Goal

Make logout safe under concurrency.

## Done when

go test -race ./auth/... passes

## Context summary

We found a race between Logout and Refresh.

## Relevant files

- auth/session.go:40-88
- auth/rotate.go:12
- README.md

## Logs

```
WARNING: DATA RACE
Read at 0x00c000
```

## Artifacts

- a-0123456789ab

## Images

- /home/u/.cce/attachments/s1/shot.png

## Notes from the user

Do not touch the DB schema.

## Additional instructions

- also add a test
  [image: /x.png]

## Reporting back

You are running headless. Finish with a final message that states what you did, the outcome against the done-when criteria, and anything the delegator must know. That message is returned as the task result.
