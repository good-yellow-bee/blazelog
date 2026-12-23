<?php
// Plain PHP script outside Shopware: causes an uncaught PHP fatal error with the ID from PATH_INFO.
$id = basename((string) ($_SERVER['PATH_INFO'] ?? 'unknown'));
$e = new RuntimeException($id . ' plain php fatal');
file_put_contents('/state/caused.jsonl', json_encode([
    'id' => $id,
    'time' => time(),
    'class' => RuntimeException::class,
    'file' => $e->getFile(),
    'line' => $e->getLine(),
]) . "\n", FILE_APPEND | LOCK_EX);
throw $e;
