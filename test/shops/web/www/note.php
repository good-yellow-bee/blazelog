<?php

/** Notes an error in /state, outside the logs, before it happens. */
function blz_note(string $id, string $class, string $file, int $line): void
{
    file_put_contents('/state/caused.jsonl', json_encode(['id' => $id, 'time' => time(), 'class' => $class,
        'file' => $file, 'line' => $line]) . "\n", FILE_APPEND | LOCK_EX);
}

/** Throws after noting where the log will say it happened: for a chain PHP names the first cause. */
function blz_throw(Throwable $e): never
{
    for ($first = $e; $first->getPrevious(); $first = $first->getPrevious());
    blz_note(strtok($first->getMessage(), ' '), get_class($first), $first->getFile(), $first->getLine());
    throw $e;
}
