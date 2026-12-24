<?php
declare(strict_types=1);

namespace Blz\Trigger\Cron;

use Blz\Trigger\Model\Note;

/** Fails once for each ID that stands in the queue, one per run. */
class Fail
{
    public function execute(): void
    {
        $file = fopen('/state/cron.queue', 'c+');
        flock($file, LOCK_EX); // held until the rest is written back, so that no ID added meanwhile is lost
        $queue = preg_split('/\n/', stream_get_contents($file), -1, PREG_SPLIT_NO_EMPTY);
        $id = array_shift($queue);
        ftruncate($file, 0);
        rewind($file);
        fwrite($file, implode("\n", $queue));
        fclose($file);
        if ($id === null) {
            return;
        }
        // Cron logs the message and then the whole exception. The ID is only in the previous exception,
        // so it stands in the second of those entries alone.
        $e = new \RuntimeException('cron job failed', 0, new \RuntimeException($id . ' brak danych'));
        Note::write($id, $e);
        throw $e;
    }
}
