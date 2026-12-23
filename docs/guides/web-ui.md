# Web UI Guide

Open `https://<your server>:8080` and sign in. The first account is `admin`, see [First Run](first-run.md#6-open-the-web-ui).

You stay signed in for 24 hours, or 30 days with **Remember me**. A restart of the server signs everybody out. The button next to the name BlazeLog switches between light and dark.

The browser loads the chart library from `cdn.jsdelivr.net` and fonts from Google. Without access to the first, the dashboard has no charts.

## Dashboard

Choose the **Range** (15 minutes to 30 days, at first 24 hours) and how often the page refreshes (at first every 30 seconds).

| Part | Shows |
|------|-------|
| Total Logs, Errors, Warnings | Number of entries, and of those with level error and warning |
| Log Volume | All entries and errors over time |
| Log Levels | Shares of warning, error, fatal and all other levels |
| Top Sources | Sources with the most entries |
| HTTP Status | Requests by 2xx, 3xx, 4xx and 5xx |

## Logs

### Filters

| Filter | Finds |
|--------|-------|
| Search | Text in the message, see the search modes below |
| Time Range | The last 15 minutes to 30 days |
| Level | debug, info, warning, error, fatal, or unknown: entries whose level the agent could not tell |
| Project | Entries of one project |

**Show Advanced** has more:

| Filter | Finds |
|--------|-------|
| Advanced Filter | An expression, such as `level == "error" OR http_status >= 500`. The icon next to it explains the syntax. While it is set, only the project and the time range apply besides it |
| Source | The exact `name` of a source in the agent's config |
| Type | The [log format](log-formats/README.md) |
| Search Mode | How Search works |

| Search mode | Finds messages with |
|-------------|---------------------|
| Token (default) | This one whole word |
| Phrase | All of these whole words, in any order |
| Substring | This text anywhere, also inside words. Slower |

All three distinguish upper and lower case. In Token and Phrase a word has only letters and digits: `payment_failed`, a path or a class name gives an error, so use Substring for them.

### Live

Click **Paused** to switch live on. The page then reloads the newest entries with the current filters every 5 seconds:

- It waits while the tab is hidden, while an entry or the export is open, and while you are further down the list (**Live, on hold**).
- It stops when you change the page, click **Live**, or a reload fails; the entries then stay on the screen.

### One Entry

Click a row to see the whole message, the stack trace, the parsed fields, the labels, the HTTP request, and the agent and file it came from.

- **View Context** shows what the same agent sent for the same project just before and after.
- **Copy JSON** copies the entry.

Placeholders such as `[email]` stand for [masked data](../SECURITY.md#masking).

### Export

**Export** downloads the entries that match the current filters, newest first, as JSON or CSV: at most 100, 500, 1,000 or 5,000.

## Settings

Only for admins.

- **Projects:** create, rename and delete projects, and choose their members. Deleting a project deletes its log entries too; the window names how many.
- **Users:** create and delete accounts, change email and role, set a new password.

What each role sees: [Roles](../SECURITY.md#roles). Agents are managed on the [command line](../CLI.md#agents).

## Problems

See [Troubleshooting](../TROUBLESHOOTING.md#web-ui-and-api).
