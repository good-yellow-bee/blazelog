<?php declare(strict_types=1);

namespace Blz\Trigger\Controller;

use Blz\Trigger\Message\BlzMessage;
use Doctrine\DBAL\Connection;
use Psr\Log\LoggerInterface;
use Symfony\Component\HttpFoundation\Request;
use Symfony\Component\HttpFoundation\Response;
use Symfony\Component\Messenger\MessageBusInterface;
use Symfony\Component\Routing\Attribute\Route;
use Twig\Environment;

#[Route(defaults: ['_routeScope' => ['storefront']])]
class TriggerController
{
    public function __construct(
        private readonly LoggerInterface $logger,
        private readonly LoggerInterface $esLogger,
        private readonly LoggerInterface $blzLogger,
        private readonly Connection $connection,
        private readonly MessageBusInterface $bus,
        private readonly Environment $twig,
    ) {
    }

    private function note(string $id, string $class, string $file, int $line): void
    {
        file_put_contents('/state/caused.jsonl', json_encode([
            'id' => $id,
            'time' => time(),
            'class' => $class,
            'file' => $file,
            'line' => $line,
        ]) . "\n", FILE_APPEND | LOCK_EX);
    }

    private function throwBoth(\Throwable $e, string $to): never
    {
        if ($to === 'nginx') {
            // Send to nginx FastCGI stderr while the request is still open (before fastcgi_finish_request).
            ini_set('error_log', '');
            error_reporting(E_ALL);
            restore_error_handler();
            restore_error_handler();
            trigger_error($e->getMessage(), E_USER_WARNING);
            throw $e;
        }
        register_shutdown_function(static function () use ($e): void {
            restore_exception_handler();
            throw $e;
        });
        throw $e;
    }

    private function deep(string $id, int $frames, string $to): never
    {
        if ($frames > 0) {
            $this->deep($id, $frames - 1, $to);
        }
        $e = new \RuntimeException($id . ' deep');
        $this->note($id, \RuntimeException::class, $e->getFile(), $e->getLine());
        $this->throwBoth($e, $to);
    }

    #[Route(path: '/blz/{id}', name: 'frontend.blz.trigger', methods: ['GET'])]
    public function trigger(string $id, Request $request): Response
    {
        $kind = (string) $request->query->get('blz', 'exception');
        $to = (string) $request->query->get('to', '');
        if ($to === 'nginx') {
            ini_set('error_log', '');
        }

        switch ($kind) {
            case 'exception':
                $e = new \RuntimeException($id . ' Nie zapisano zamówienia', 0, new \RuntimeException($id . " Brak stanu dla jan.kowalski@example.com, tel. 600 100 200\n\npozycja 2"));
                $this->note($id, \RuntimeException::class, $e->getFile(), $e->getLine());
                $this->throwBoth($e, $to);

            case 'deep':
                $this->deep($id, 5000, $to);

            case 'polish':
                $product = is_file('/state/product') ? trim((string) file_get_contents('/state/product')) : 'Kubek „Zażółć gęślą jaźń”';
                $folder = '/var/www/html/var/cache/zażółć gęślą';
                if (!is_dir($folder)) {
                    @mkdir($folder, 0777, true);
                }
                $file = $folder . '/jaźń.php';
                if (!is_file($file)) {
                    file_put_contents($file, '<?php return new RuntimeException("$id $product");');
                }
                $e = include $file;
                $this->note($id, \RuntimeException::class, $file, 1);
                $this->throwBoth($e, $to);

            case 'latin2':
                $bad = iconv('UTF-8', 'ISO-8859-2', 'Zażółć gęślą jaźń') ?: throw new \LogicException('iconv failed');
                $e = new \RuntimeException($id . ' ' . $bad);
                $this->note($id, \RuntimeException::class, $e->getFile(), $e->getLine());
                $this->throwBoth($e, $to);

            case 'warning':
                error_reporting(E_ALL);
                restore_error_handler();
                restore_error_handler();
                $this->note($id, '', __FILE__, __LINE__ + 1);
                $unused = [][$id];
                return new Response('done ' . (string) $unused);

            case 'deprecated':
                error_reporting(E_ALL);
                restore_error_handler();
                restore_error_handler();
                $this->note($id, '', __FILE__, __LINE__ + 1);
                trigger_error($id . ' old call', E_USER_DEPRECATED);
                return new Response('done');

            case 'database':
                $this->note($id, '', '', 0);
                $table = 'blz_Zażółć_' . str_replace('`', '', $id);
                $this->connection->executeQuery("SELECT 1 FROM `{$table}`");
                return new Response('done');

            case 'twig':
                $this->note($id, '', '', 0);
                $obj = new class {
                    public function fail(string $marker): string
                    {
                        throw new \RuntimeException($marker . ' twig template error');
                    }
                };
                return new Response($this->twig->render('@BlzTrigger/storefront/blz_broken.html.twig', [
                    'blz_id' => $id,
                    'blz_obj' => $obj,
                ]));

            case 'es':
                $product = is_file('/state/product') ? trim((string) file_get_contents('/state/product')) : 'Kubek „Zażółć gęślą jaźń”';
                $this->note($id, '', '', 0);
                $this->esLogger->error($id . ' Indeksowanie nie powiodło się: ' . $product . ', anna.nowak@example.com', ['index' => 'sw_product']);
                return new Response('done');

            case 'queue':
                $this->bus->dispatch(new BlzMessage($id));
                return new Response('done');

            case 'big':
                $this->note($id, '', '', 0);
                $this->logger->error($id . str_repeat(' odpowiedź bramki', 60000));
                return new Response('done');

            case 'debug':
                $this->note($id, '', '', 0);
                $this->blzLogger->debug($id . ' step');
                return new Response('done');

            case 'info':
                $this->note($id, '', '', 0);
                $this->blzLogger->info($id . ' step');
                return new Response('done');

            case 'text':
                $this->note($id, '', '', 0);
                error_log($id . ' step done');
                return new Response('done');

            case 'raw':
                $this->note($id, '', '', 0);
                error_log($id . " no known format\n", 3, '/var/www/html/var/log/prod-raw-' . $id . '.log');
                return new Response('done');

            default:
                return new Response('unknown kind', 400);
        }
    }
}
