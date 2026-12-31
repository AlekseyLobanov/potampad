# Your first PotamPad session

Open the [public demo](https://code.ld.likemath.me/) with sample code or start
[a local instance](../README.md#quick-start-with-docker-compose). On a local
instance, use two browser profiles on the same computer. A localhost link on a
different computer points back to that computer.

## Invite someone

Enter a display name, keep the suggested alias or choose an available one, and
select **Create room**. If public creation is disabled, ask the instance
administrator to create a room for you.

| What you have | What to do with it |
| --- | --- |
| Participant link | Share it with the people who will join and edit. They enter their own display names. |
| Reviewer link or secret | Save it privately before closing the invitation dialog. It grants access to history and reviewer controls. |
| Group review link | Give it only to an authorized reviewer. Its scope and permissions come from the group administrator. |

To try both sides, open the participant link in a private window. Wait for
**Synced** and type a few lines. The other window shows the edits and cursor.
Avoid including room links or secrets in screenshots and bug reports.

## Run a small program

In a Python room, open **Room actions** as the reviewer and enable **Code
execution** if the room policy allows it. Enter this in the participant window.

```python
trails = {"River Loop": 45, "Pine Ridge": 75}
minutes = 60
print([name for name, duration in trails.items() if duration <= minutes])
```

Choose **Run**. The first run may take longer while the browser loads the
runtime. Change `minutes` to `90` and run again. Both trails now fit. Open
**History** and select the earlier run to inspect its code and output.
Editing supports more languages than execution. The available runtimes are
[Python and Go](https://github.com/AlekseyLobanov/potampad-frontend/blob/master/docs/execution.md).

## Review an interview

1. Open **History** as the reviewer. Select a revision or a point on the
   timeline. Other people can continue editing while you read.
2. Use **Play** to replay changes. Enable **Skip long pauses** to move through
   idle periods. Use the comparison controls to examine two revisions.
3. Choose **Add note** on the timeline, write a question and select **Save note**.
   Use **Back to live** to resume following the document.
4. Save **Export JSON** before the retention period ends. Treat the download
   as private. It contains the session history and may include deleted text.
   Open it with **Open history file** on the home page to review locally.

If participant context tracking is enabled, visibility, focus and connection
changes can appear in the review. Tell participants about collection beforehand.
These signals alone cannot explain why someone left a tab or disconnected.

## Organize a class

An administrator can open [Administration](operations.md#administrator-access)
and choose **Room Groups**.

1. Choose **Create group** and set the retention date if you want automatic
   cleanup. A time limit controls work time. Retention controls how long data
   remains available.
2. Choose **Create room** for each assignment or participant. Check the task,
   time window and any Python resources before the first admission. Upload
   datasets before participants join, when file bindings can still change.
3. Send each person the participant link for their room. Keep reviewer links
   separate. Choose **Review**, then **Review links**. Issue a separate
   link for each reviewer and save it when shown. It covers **all current and
   future rooms** in the group, including code and notes. Reviewers can manage
   admission, deadlines and, where allowed, code execution. Grant permission
   to end rooms only if needed. Set an expiry or revoke the link after use.
4. Follow progress from the overview. Open a room to review its history.
   When applying a group action, check individual outcomes for rooms that were
   skipped or changed while the operation was running.
5. Choose **Download ZIP** to capture the group at a common point in time.
   Check `is_final` in the manifest if you need a final submission. An archive
   made during the session can include work in progress. See the
   [archive format](../api/downloads.md) for private files and execution details.

## End a room or remove data

**End room** stops the session. Reviewers can still inspect retained history.
An ordinary room follows its own retention policy. A grouped room follows the
group retention date, even after it closes. With no group retention date,
grouped rooms are retained indefinitely unless deleted.

Export any work you need before deleting a room or group. Group deletion cuts
off access immediately and removes the data in the background. Treat exported
files and backups separately when planning deletion.
