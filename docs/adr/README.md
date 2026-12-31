# Architecture decisions

Start with [the path of an edit](../architecture.md). Each record explains
the decision at the time it was made. For current deployment behavior, see
[operations](../operations.md) and [instance health](../health.md).

| Area | Decisions |
| --- | --- |
| Application | [Composition](0001-composition.md), [instance health](0021-instance-health.md) |
| Concurrent editing | [Synchronization](0002-sync.md), [ordered delivery](0006-ordered-delivery.md), [room and group locks](0020-room-write-group-lock.md) |
| Persistence | [Room storage](0003-room-storage.md), [canonical edits](0007-canonical-edit-storage.md), [closed-room archives](0008-closed-room-archive.md) |
| Access and configuration | [Room policy](0004-room-policy.md), [sessions](0005-room-sessions.md), [runtime protection](0015-runtime-protection.md), [settings validation](0016-settings-validation.md) |
| Review | [Analytics](0009-analytics-metrics.md), [portable replay](0010-portable-export-replay.md), [group analytics](0019-group-scoped-analytics.md), [portable history v2](0022-portable-history-v2.md), [history signing](0023-history-signing.md) |
| Classes | [Classroom storage](0014-classroom.md), [runtime and dataset identity](0017-immutable-runtime-and-datasets.md), [durable group operations](0018-durable-classroom-operations.md) |
