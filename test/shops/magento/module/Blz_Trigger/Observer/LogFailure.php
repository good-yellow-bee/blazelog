<?php
declare(strict_types=1);

namespace Blz\Trigger\Observer;

use Blz\Trigger\Model\Note;
use Magento\Framework\Event\Observer;
use Magento\Framework\Event\ObserverInterface;
use Psr\Log\LoggerInterface;

/** Catches an error and logs it: the text in system.log, the exception in exception.log. */
class LogFailure implements ObserverInterface
{
    public function __construct(private readonly LoggerInterface $logger)
    {
    }

    public function execute(Observer $observer): void
    {
        $id = (string) $observer->getData('id');
        try {
            throw new \LogicException($id . ' Obserwator nie zapisał stanu', 0, new \RuntimeException($id . ' Brak rekordu anna.nowak@example.com'));
        } catch (\LogicException $e) {
            Note::write($id, $e);
            $this->logger->error($e->getMessage() . ', jan.kowalski@example.com');
            $this->logger->critical($e);
        }
    }
}
