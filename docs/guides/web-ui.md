# Web UI Guide

BlazeLog provides a web-based user interface for monitoring logs and managing projects and users.

---

## Accessing the UI

### URL and Port

```yaml
# server.yaml
server:
  http_address: ":8080"
```

Access the UI at `http://your-server:8080`

### Authentication

BlazeLog uses session-based authentication:

1. Navigate to the login page
2. Enter your username and password
3. Sessions expire after 24 hours of inactivity

---

## Dashboard

The dashboard provides an overview of your log data.

### Stats Cards

| Metric | Description |
|--------|-------------|
| Total Logs | Count of logs in selected time range |
| Errors | Count of error-level logs |
| Warnings | Count of warning-level logs |

### Charts

| Chart | Description |
|-------|-------------|
| Log Volume | Time-series of total logs and errors |
| Log Levels | Donut chart showing level distribution |
| Top Sources | Horizontal bar chart of busiest sources |
| HTTP Status | Bar chart of 2xx/3xx/4xx/5xx responses |

### Time Range

Select the time range for dashboard data:
- 15 minutes
- 1 hour
- 6 hours
- 24 hours (default)
- 7 days
- 30 days

### Auto-Refresh

Enable automatic dashboard refresh:
- Off (manual only)
- 10 seconds
- 30 seconds (default)
- 1 minute
- 5 minutes

---

## Log Viewer

The log viewer lists, searches and exports log entries.

### Search and Filters

| Filter | Description |
|--------|-------------|
| Search | Full-text search across log messages |
| Time Range | Filter by time window |
| Level | Filter by log level (debug, info, warning, error, fatal, unknown) |
| Project | Filter by project |
| Source | Filter by log source name |
| Type | Filter by log type (nginx, apache, magento, etc.) |
| Search Mode | Token (word match), Substring, or Phrase |

### Search Modes

- **Token**: Matches whole words (default, fastest)
- **Substring**: Matches any part of message
- **Phrase**: Matches exact phrase

### Live

Click **Paused** to switch live on. The page then reloads the newest entries with the current filters every 5 seconds:
- It waits while the tab is hidden, while an entry or the export is open, and while you are further down the list (**Live, on hold**)
- It stops when you change the page, click **Live**, or a request fails; the entries stay on the screen after a failure

### Log Details

Click any log row to view details:
- Full timestamp and level
- Source and log type
- Agent ID and file path
- HTTP request details (if applicable)
- Full message and, if present, the stack trace
- Parsed fields and labels

### Export

Export logs with current filters:
- **Formats**: JSON or CSV
- **Limits**: 100, 500, 1,000, or 5,000 records

---

## Settings

### Projects

**Path**: `/settings/projects`

**Access**: Admin only

Manage projects and their members. Deleting a project deletes its log entries too; the window names how many.

### Users

**Path**: `/settings/users`

**Access**: Admin only

Manage user accounts and roles:
- Create new users
- Edit user roles
- Disable/enable accounts
- Reset passwords

---

## User Roles

| Role | View logs of | Settings |
|------|--------------|----------|
| viewer | Own projects | No |
| operator | Own projects | No |
| admin | All projects | Yes |

Alert rules and SSH connections have no pages in this version.

---

## Keyboard Shortcuts

| Shortcut | Action |
|----------|--------|
| `Esc` | Close modal dialogs |
| `Enter` | Submit forms (when focused) |

---

## Browser Requirements

BlazeLog Web UI supports modern browsers:

| Browser | Minimum Version |
|---------|-----------------|
| Chrome | 90+ |
| Firefox | 88+ |
| Safari | 14+ |
| Edge | 90+ |

**Required Features**:
- JavaScript enabled
- Cookies enabled (for session)

---

## Mobile Support

The UI is responsive and works on tablets and large phones. For best experience:
- Use landscape orientation on tablets
- Some tables may scroll horizontally on small screens
- Export functionality works on all devices

---

## Troubleshooting

### Can't Login

1. **Check credentials**: Verify username/password
2. **Check server logs**: Look for auth failures
3. **Clear cookies**: Try clearing site cookies

### Dashboard Not Loading

1. **Check browser console**: Look for JavaScript errors
2. **Check network tab**: Verify API requests succeed
3. **Check server health**: Ensure server is running

### Slow Performance

1. **Reduce time range**: Use shorter time windows
2. **Add filters**: Filter by level, source, or type
3. **Check server resources**: Monitor CPU/memory

---

## See Also

- [Configuration Reference](../CONFIGURATION.md) - Server configuration
- [Troubleshooting Guide](../TROUBLESHOOTING.md) - General troubleshooting
