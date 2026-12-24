<?php declare(strict_types=1);

namespace Blz\Trigger\Message;

class BlzMessageHandler
{
    public function __invoke(BlzMessage $message): void
    {
        $e = new \RuntimeException($message->id . ' queue job failed');
        file_put_contents('/state/caused.jsonl', json_encode([
            'id' => $message->id,
            'time' => time(),
            'class' => '',
            'file' => '',
            'line' => 0,
        ]) . "\n", FILE_APPEND | LOCK_EX);
        throw $e;
    }
}
