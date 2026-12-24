<?php
declare(strict_types=1);

namespace Blz\Trigger\Model;

/** What the trigger was asked for, outside the logs. */
class Note
{
    public static function write(string $id, ?\Throwable $e = null, string $class = ''): void
    {
        file_put_contents('/state/caused.jsonl', json_encode([
            'id' => $id,
            'time' => time(),
            'class' => $class,
            'file' => $e?->getFile() ?? '',
            'line' => $e?->getLine() ?? 0,
        ]) . "\n", FILE_APPEND | LOCK_EX);
    }
}
