<?php
declare(strict_types=1);

namespace Blz\Trigger\Cron;

use Blz\Trigger\Model\Note;

/** Fails once for each ID that stands in the queue, one per run. */
class Fail
{
    public function execute(): void
    {
        $queue = @file('/state/cron.queue', FILE_IGNORE_NEW_LINES | FILE_SKIP_EMPTY_LINES);
        if (!$queue) {
            return;
        }
        $id = array_shift($queue);
        file_put_contents('/state/cron.queue', implode("\n", $queue), LOCK_EX);
        // Cron logs the message and then the whole exception. The ID is only in the previous exception,
        // so it stands in the second of those entries alone.
        $e = new \RuntimeException('cron job failed', 0, new \RuntimeException($id . ' brak danych'));
        Note::write($id, $e);
        throw $e;
    }
}
