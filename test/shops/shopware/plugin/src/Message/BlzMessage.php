<?php declare(strict_types=1);

namespace Blz\Trigger\Message;

class BlzMessage
{
    public function __construct(public readonly string $id)
    {
    }
}
