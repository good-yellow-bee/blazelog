<?php
declare(strict_types=1);

namespace Blz\Trigger\Controller\Fail;

use Blz\Trigger\Model\Note;
use Magento\Framework\App\Action\HttpGetActionInterface;
use Magento\Framework\App\RequestInterface;
use Magento\Framework\App\ResourceConnection;
use Magento\Framework\Controller\Result\Raw;
use Magento\Framework\Controller\Result\RawFactory;
use Magento\Framework\Event\ManagerInterface;
use Magento\Framework\View\Element\Template;
use Magento\Framework\View\LayoutInterface;
use Psr\Log\LoggerInterface;

/** Fails in the way "blz" names, under the ID in the path. */
class Index implements HttpGetActionInterface
{
    public function __construct(
        private readonly RequestInterface $request,
        private readonly RawFactory $results,
        private readonly ResourceConnection $resources,
        private readonly ManagerInterface $events,
        private readonly LayoutInterface $layout,
        private readonly LoggerInterface $logger,
    ) {
    }

    public function execute(): Raw
    {
        $id = (string) $this->request->getParam('id');
        $kind = (string) $this->request->getParam('blz', 'exception');
        $to = (string) $this->request->getParam('to', '');

        switch ($kind) {
            case 'exception':
                return $this->fail($id, $to, new \RuntimeException($id . ' Nie zapisano zamówienia', 0, new \RuntimeException($id . " Brak stanu dla jan.kowalski@example.com, tel. 600 100 200\n\npozycja 2")));

            case 'deep':
                return $this->deep($id, $to, 3000);

            case 'polish':
                $product = 'Kubek „Zażółć gęślą jaźń”';
                $folder = '/var/www/html/var/zażółć gęślą';
                if (!is_dir($folder)) {
                    @mkdir($folder, 0777, true);
                }
                $file = $folder . '/jaźń.php';
                if (!is_file($file)) {
                    file_put_contents($file, '<?php return new RuntimeException("$id $product");');
                }
                return $this->fail($id, $to, include $file);

            case 'latin2':
                return $this->fail($id, $to, new \RuntimeException($id . ' ' . (iconv('UTF-8', 'ISO-8859-2', 'Zażółć gęślą jaźń') ?: throw new \LogicException('iconv failed'))));

            case 'database':
                $this->renamed($id, 'design_change');
                break;

            case 'sqltable':
                $this->renamed($id, 'catalog_category_product_index_store1');
                break;

            case 'observer':
                $this->events->dispatch('blz_fail', ['id' => $id]);
                break;

            case 'template':
                Note::write($id);
                $block = $this->layout->createBlock(Template::class, 'blz.broken', ['data' => ['blz_id' => $id]]);
                $block->setTemplate('Blz_Trigger::broken.phtml');
                // The layout catches what a block throws and logs it, as on any page of the shop.
                $this->layout->renderElement('blz.broken', false);
                break;

            case 'cron':
                file_put_contents('/state/cron.queue', "\n" . $id . "\n", FILE_APPEND | LOCK_EX);
                break;

            case 'big':
                Note::write($id);
                $this->logger->error($id . str_repeat(' odpowiedź bramki', 60000));
                break;

            case 'info':
                Note::write($id);
                $this->logger->info($id . ' step');
                break;

            case 'text':
                Note::write($id);
                error_log($id . ' step done');
                break;

            default:
                return $this->results->create()->setHttpResponseCode(400)->setContents('unknown kind');
        }
        return $this->results->create()->setContents('done');
    }

    private function deep(string $id, string $to, int $frames): Raw
    {
        if ($frames > 0) {
            return $this->deep($id, $to, $frames - 1);
        }
        return $this->fail($id, $to, new \RuntimeException($id . ' deep'));
    }

    /** Thrown to Magento, or left uncaught for PHP's log or for nginx. */
    private function fail(string $id, string $to, \Throwable $e): Raw
    {
        Note::write($id, $e, $to === '' ? '' : $e::class);
        if ($to === '') {
            throw $e;
        }
        // As Magento does for an error it handles itself, so that system.log gets the message either way.
        $this->logger->error($e->getMessage());
        if ($to === 'nginx') {
            ini_set('error_log', ''); // to FastCGI stderr
        }
        register_shutdown_function(static function () use ($e): never {
            throw $e;
        });
        return $this->results->create()->setContents('done');
    }

    /** The table is away for one query. The lock keeps parallel requests from renaming it twice. */
    private function renamed(string $id, string $name): void
    {
        $connection = $this->resources->getConnection();
        $table = $this->resources->getTableName($name);
        Note::write($id);
        $connection->fetchOne('SELECT GET_LOCK(?, 60)', ['blz_rename']);
        try {
            $connection->query("RENAME TABLE `{$table}` TO `{$table}_blz`");
            try {
                $connection->fetchOne("SELECT 1 FROM `{$table}` /* {$id} */");
            } finally {
                $connection->query("RENAME TABLE `{$table}_blz` TO `{$table}`");
            }
        } finally {
            $connection->fetchOne('SELECT RELEASE_LOCK(?)', ['blz_rename']);
        }
    }
}
