<?php
// The application of the throwaway server: fails in the way named in /index.php/<id>?blz=<kind>&to=<output>.
// All data is invented.
require __DIR__ . '/note.php';

$id = basename($_SERVER['PATH_INFO'] ?? '');
if (($_GET['to'] ?? '') === 'php') {
    ini_set('error_log', '/logs/php/error.log');
}

function blz_deep(string $id, int $frames): void
{
    $frames > 0 ? blz_deep($id, $frames - 1) : blz_throw(new RuntimeException("$id deep"));
}

switch ($_GET['blz'] ?? '') {
    case 'exception':
        $cause = new LogicException("$id Brak stanu dla jan.kowalski@example.com, tel. 600 100 200\n\npozycja 2");
        blz_throw(new RuntimeException("$id Nie zapisano zamówienia", 0, $cause));
    case 'deep':
        blz_deep($id, 5000);
    case 'polish': // an error in a file with Polish letters and a space in its path
        $folder = '/state/zażółć gęślą';
        is_dir($folder) || mkdir($folder, 0777, true);
        file_put_contents("$folder/jaźń.php", '<?php blz_note($id, "RuntimeException", __FILE__, 1); throw new RuntimeException("$id Zażółć gęślą jaźń");');
        include "$folder/jaźń.php";
        break;
    case 'latin2':
        blz_throw(new RuntimeException("$id " . (iconv('UTF-8', 'ISO-8859-2', 'Zażółć gęślą jaźń') ?: throw new LogicException('iconv failed'))));
    case 'warning':
        blz_note($id, '', __FILE__, __LINE__ + 1);
        echo [][$id];
        break;
    case 'deprecated':
        blz_note($id, '', __FILE__, __LINE__ + 1);
        trigger_error("$id old call", E_USER_DEPRECATED);
        break;
    case 'info':
        blz_note($id, '', __FILE__, __LINE__ + 1);
        trigger_error("$id step");
        break;
    case 'database':
        blz_note($id, 'PDOException', __FILE__, __LINE__ + 2);
        $db = new PDO('sqlite::memory:'); // its message names the table, so the ID
        $db->query("SELECT 1 FROM \"$id Zażółć\norders\"");
        break;
    case 'payment':
        blz_note($id, '', '', 0);
        error_log("$id Karta odrzucona: Kubek „Zażółć gęślą jaźń”, anna.nowak@example.com\nkod: 51");
        break;
    case 'text':
        blz_note($id, '', '', 0);
        error_log("$id step done");
        break;
    case 'big':
        blz_note($id, '', '', 0);
        error_log($id . str_repeat(' odpowiedź bramki', 60000));
        break;
}
echo 'done';
