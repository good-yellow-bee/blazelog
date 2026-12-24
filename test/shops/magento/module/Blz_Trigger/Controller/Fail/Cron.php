<?php
declare(strict_types=1);

namespace Blz\Trigger\Controller\Fail;

use Magento\Framework\App\Action\HttpGetActionInterface;
use Magento\Framework\Controller\Result\Raw;
use Magento\Framework\Controller\Result\RawFactory;

/** Runs Magento's cron for the trigger's group, as a crontab line would. */
class Cron implements HttpGetActionInterface
{
    public function __construct(private readonly RawFactory $results)
    {
    }

    public function execute(): Raw
    {
        exec('cd /var/www/html && php bin/magento cron:run --group=blz --bootstrap=standaloneProcessStarted=1 2>&1', $output);
        return $this->results->create()->setContents(implode("\n", $output));
    }
}
