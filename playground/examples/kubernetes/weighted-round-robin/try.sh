for i in 1 2 3 4 5 6 7 8; do curl -s -H 'Host: canary.localhost' http://127.0.0.1/ | grep Name; done
